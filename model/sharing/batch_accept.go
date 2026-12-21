package sharing

import (
	"context"
	"errors"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

// BatchAcceptWorker is the worker that accepts in one batch the members of a
// drive who are on the stack of its owner and trust it (ADR 014).
const BatchAcceptWorker = "share-batch-accept"

// BatchAcceptTimeout is the timeout of a batch run. Each run schedules the
// next one after it, in case it stops on the way.
const BatchAcceptTimeout = 5 * time.Minute

// batchStartDelay lets the caller that added the members release its lock.
const batchStartDelay = time.Second

var errNotAcceptedByBatch = errors.New("sharing: the batch cannot accept this member")

// BatchAcceptMessage is the message of a batch run.
type BatchAcceptMessage struct {
	SharingID string `json:"sharing_id"`
}

// markLocalMembers marks for the batch the members of a drive who wait for an
// invitation, are on this stack and trust the owner. The batch is scheduled
// before the write, so that a crash after the write still starts it.
func (s *Sharing) markLocalMembers(inst *instance.Instance) error {
	if !s.Drive {
		return nil
	}
	states := make(map[int]string)
	for i := 1; i < len(s.Members); i++ {
		if !s.Credentials[i-1].Batch && s.Members[i].Status == MemberStatusMailNotSent &&
			s.localRecipient(&s.Members[i]) != nil {
			states[i] = s.Credentials[i-1].State
		}
	}
	if len(states) == 0 {
		return nil
	}
	if err := scheduleBatchAccept(inst, s.SID, batchStartDelay); err != nil {
		return err
	}
	mark := func(sh *Sharing) {
		for i, state := range states {
			if i < len(sh.Members) && sh.Members[i].Status == MemberStatusMailNotSent &&
				sh.Credentials[i-1].State == state {
				sh.Credentials[i-1].Batch = true
			}
		}
	}
	mark(s)
	return updateSharingWithConflictRetry(inst, s, 3, func(latest *Sharing) bool {
		mark(latest)
		return false
	})
}

// localRecipient returns the instance of a member who is on this stack and
// trusts the owner, or nil.
func (s *Sharing) localRecipient(m *Member) *instance.Instance {
	if m.Instance == "" {
		return nil
	}
	recipient := LocalInstanceFromURL(m.Instance)
	if recipient == nil || !IsTrustedMember(recipient, &s.Members[0]) {
		return nil
	}
	return recipient
}

func scheduleBatchAccept(inst *instance.Instance, sharingID string, delay time.Duration) error {
	t, err := job.NewTrigger(inst, job.TriggerInfos{
		Type:       "@in",
		WorkerType: BatchAcceptWorker,
		Arguments:  delay.String(),
	}, BatchAcceptMessage{SharingID: sharingID})
	if err != nil {
		return err
	}
	return job.System().AddTrigger(t)
}

// AcceptLocalMembers runs the batch of a sharing: it invites and accepts its
// marked members, one at a time, without HTTP. A member that fails gets the
// ordinary invitation when the run ends.
func AcceptLocalMembers(ctx context.Context, inst *instance.Instance, msg BatchAcceptMessage) error {
	mu := config.Lock().LongOperation(inst, "sharings/"+msg.SharingID+"/batch")
	if err := mu.Lock(); err != nil {
		return err
	}
	defer mu.Unlock()

	s, err := FindSharing(inst, msg.SharingID)
	if couchdb.IsNotFoundError(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !s.Owner || len(s.markedMembers(nil)) == 0 {
		return nil
	}
	if err := scheduleBatchAccept(inst, s.SID, BatchAcceptTimeout+time.Minute); err != nil {
		return err
	}

	log := inst.Logger().WithNamespace("sharing")
	tried := make(map[string]bool) // by state
	accepted, failed := 0, 0
	for ctx.Err() == nil {
		indexes := s.markedMembers(tried)
		if len(indexes) == 0 {
			break
		}
		codes, err := s.createInteractCodes(inst, indexes)
		if err != nil {
			return err
		}
		for _, i := range indexes {
			if ctx.Err() != nil {
				break
			}
			m := s.Members[i]
			state := s.Credentials[i-1].State
			if err := s.acceptLocalMember(inst, i, interactCodeOf(codes, &m, i)); err != nil {
				log.Warnf("Batch of %s: member %d gets the ordinary invitation: %s", s.SID, i, err)
				failed++
			} else {
				accepted++
			}
			tried[state] = true
		}
		// Members can be added while the batch works
		if s, err = FindSharing(inst, msg.SharingID); err != nil {
			return err
		}
	}
	log.Infof("Batch of %s: %d accepted, %d failed", s.SID, accepted, failed)

	if accepted > 0 {
		s.NotifyRecipients(inst)
	}
	if err := s.clearBatchMarks(inst, tried); err != nil {
		return err
	}
	if failed > 0 {
		return s.sendInvitations(inst, nil, false)
	}
	return nil
}

// markedMembers returns the indexes of the marked members whose state is not
// in skip.
func (s *Sharing) markedMembers(skip map[string]bool) []int {
	var indexes []int
	for i := 1; i < len(s.Members) && i <= len(s.Credentials); i++ {
		if c := s.Credentials[i-1]; c.Batch && !skip[c.State] {
			indexes = append(indexes, i)
		}
	}
	return indexes
}

// clearBatchMarks removes the marks of the members with these states, in one
// write.
func (s *Sharing) clearBatchMarks(inst *instance.Instance, states map[string]bool) error {
	unmark := func(sh *Sharing) bool {
		changed := false
		for i := range sh.Credentials {
			if sh.Credentials[i].Batch && states[sh.Credentials[i].State] {
				sh.Credentials[i].Batch = false
				changed = true
			}
		}
		return changed
	}
	if !unmark(s) {
		return nil
	}
	return updateSharingWithConflictRetry(inst, s, 3, func(latest *Sharing) bool {
		return !unmark(latest)
	})
}

// acceptLocalMember invites and accepts the member at index i, who is on this
// stack, with the checks of the recipient's routes that it skips. A nil error
// means that the member needs nothing more from the batch.
func (s *Sharing) acceptLocalMember(inst *instance.Instance, i int, code string) error {
	m := &s.Members[i]
	c := s.Credentials[i-1]
	// Ready without the mark cleared: a run stopped between the two sides.
	if m.Status != MemberStatusMailNotSent && m.Status != MemberStatusReady {
		return nil // revoked, or invited in another way meanwhile
	}
	recipient := s.localRecipient(m)
	if recipient == nil || recipient.CheckInstanceBlocked() || tosBlocked(recipient) {
		return errNotAcceptedByBatch
	}
	if code == "" {
		return ErrInvalidSharing
	}

	r, err := s.invitation(inst, &s.Credentials[i-1], code)
	if err != nil {
		return err
	}
	if err := r.CreateRequest(recipient); err != nil {
		if errors.Is(err, ErrAlreadyAccepted) {
			return nil // the pair is complete
		}
		return err
	}
	if err := r.CreateDriveShortcut(recipient, false); err != nil {
		return err
	}

	// After CreateRequest, which takes the same lock when the request exists
	unlock, err := r.lockAcceptance(recipient)
	if err != nil {
		return err
	}
	defer unlock()
	if r.Active {
		return nil
	}
	if r.Owner || !r.Drive || len(r.Members) == 0 || r.Members[0].Instance != s.Members[0].Instance ||
		len(r.Credentials) != 1 || r.Credentials[0].State != c.State ||
		!IsTrustedMember(recipient, &r.Members[0]) {
		return errNotAcceptedByBatch // the request was replaced meanwhile
	}
	// The owner holds the client of a first answer: a revocation would leave it
	if c.Client != nil {
		first := &Credentials{InboundClientID: c.Client.ClientID}
		if err := DeleteOAuthClient(recipient, &r.Members[0], first); err != nil {
			return err
		}
	}

	answer, err := r.prepareAnswer(recipient, c.State)
	if err != nil {
		return err
	}
	back, _, err := s.processAnswer(inst, answer)
	if err != nil {
		return err
	}
	return r.saveResponse(recipient, answer.Client.ClientID, back.Credentials)
}

// tosBlocked is the check of the CheckTOSDeadlineExpired middleware.
func tosBlocked(inst *instance.Instance) bool {
	if len(inst.RegisterToken) > 0 {
		return false
	}
	if u, _ := inst.ManagerURL(instance.ManagerTOSURL); u == "" {
		return false
	}
	notSigned, deadline := inst.CheckTOSNotSignedAndDeadline()
	return notSigned && deadline == instance.TOSBlocked
}
