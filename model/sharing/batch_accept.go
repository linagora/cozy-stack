package sharing

import (
	"context"
	"errors"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/oauth"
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
// The tests make it longer, so that no run starts while they count them.
var batchStartDelay = time.Second

// batchRecoveryDelay is the delay of a run that follows a run or a write of
// marks that may stop on the way.
const batchRecoveryDelay = BatchAcceptTimeout + time.Minute

// enqueueAutoAccept is replaced by the tests.
var enqueueAutoAccept = EnqueueAutoAccept

var errNotAcceptedByBatch = errors.New("sharing: the batch cannot accept this member")

// BatchAcceptMessage is the message of a batch run.
type BatchAcceptMessage struct {
	SharingID string `json:"sharing_id"`
}

// markLocalMembers marks for the batch the members of a drive who wait for an
// invitation, are on this stack and trust the owner. A recovery run is
// scheduled before the write of new marks, and the start of the batch once
// they are saved: a crash or a slow write still gets a run. A call that finds
// marks already written restarts a lost chain of runs.
func (s *Sharing) markLocalMembers(inst *instance.Instance) error {
	// A blocked owner refuses the answers: its members keep the HTTP path.
	if !s.Drive || inst.CheckInstanceBlocked() {
		return nil
	}
	start := time.Now()
	states := make(map[int]string)
	for i := 1; i < len(s.Members); i++ {
		if !s.Credentials[i-1].BatchPending && s.Members[i].Status == MemberStatusMailNotSent &&
			s.trustingLocalRecipient(&s.Members[i]) != nil {
			states[i] = s.Credentials[i-1].State
		}
	}
	if len(states) == 0 {
		if len(s.markedMembers(nil)) == 0 {
			return nil
		}
		return scheduleBatchAccept(inst, s.SID, batchStartDelay)
	}
	if err := scheduleBatchAccept(inst, s.SID, batchRecoveryDelay); err != nil {
		return err
	}
	mark := func(sh *Sharing) {
		for i, state := range states {
			if i < len(sh.Members) && sh.Members[i].Status == MemberStatusMailNotSent &&
				sh.Credentials[i-1].State == state {
				sh.Credentials[i-1].BatchPending = true
			}
		}
	}
	// The caller sends the invitations of the members that it sees unmarked
	marked := *s
	marked.Credentials = append([]Credentials(nil), s.Credentials...)
	mark(&marked)
	if err := updateSharingWithConflictRetry(inst, &marked, 3, func(latest *Sharing) bool {
		mark(latest)
		return false
	}); err != nil {
		return err
	}
	*s = marked
	inst.Logger().WithNamespace("sharing").
		Infof("Batch of %s: %d marked in %s", s.SID, len(states), time.Since(start))
	return scheduleBatchAccept(inst, s.SID, batchStartDelay)
}

// trustingLocalRecipient returns the instance of a member who is on this
// stack and trusts the owner, or nil.
func (s *Sharing) trustingLocalRecipient(m *Member) *instance.Instance {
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
// marked members, one at a time, without HTTP. When the run ends, a member
// that failed gets the ordinary invitation, or the auto-accept job of its
// recipient if the owner has already saved its answer.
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
	log := inst.Logger().WithNamespace("sharing")
	if err := scheduleBatchAccept(inst, s.SID, batchRecoveryDelay); err != nil {
		// The next call of SendInvitations with marked members schedules one
		log.Warnf("Batch of %s: no run scheduled after this one: %s", s.SID, err)
	}

	nbFiles := s.countFiles(inst)
	// By state: tried, given the ordinary invitation, kept for the next run
	tried, failed, kept := make(map[string]bool), make(map[string]bool), make(map[string]bool)
	accepted, skipped, handedOver := 0, 0, 0
	directory := orgContacts{}
	for ctx.Err() == nil {
		indexes := s.markedMembers(tried)
		if len(indexes) == 0 {
			break
		}
		// Each answer reloads s: a member added again since has a new state,
		// and its code is created by the next pass.
		states := make(map[int]string, len(indexes))
		for _, i := range indexes {
			states[i] = s.Credentials[i-1].State
		}
		codes, err := s.createInteractCodes(inst, indexes)
		if err != nil {
			return err
		}
		for _, i := range indexes {
			if ctx.Err() != nil {
				break
			}
			state := states[i]
			if c := s.Credentials[i-1]; c.State != state || !c.BatchPending {
				continue
			}
			m := s.Members[i]
			tried[state] = true
			done, failure := s.acceptLocalMember(inst, i, s.interactCodeOf(codes, &m, i), nbFiles, directory)
			switch {
			case failure == nil && done:
				accepted++
				continue
			case failure == nil:
				skipped++
				continue
			}
			// Drop the changes in memory of the failed member
			if s, err = FindSharing(inst, msg.SharingID); err != nil {
				return err
			}
			if s.Members[i].Status != MemberStatusReady {
				log.Warnf("Batch of %s: member %d gets the ordinary invitation: %s", s.SID, i, failure)
				failed[state] = true
				continue
			}
			// The owner has saved the answer: finish it as a lost answer
			log.Warnf("Batch of %s: member %d gets its auto-accept job: %s", s.SID, i, failure)
			handedOver++
			if recipient := LocalInstanceFromURL(m.Instance); recipient != nil {
				if err := enqueueAutoAccept(recipient, s.SID, state); err != nil {
					log.Warnf("Batch of %s: no auto-accept job for member %d: %s", s.SID, i, err)
					kept[state] = true
				}
			}
		}
		// Members can be added while the batch works
		if s, err = FindSharing(inst, msg.SharingID); err != nil {
			return err
		}
	}
	log.Infof("Batch of %s: %d accepted, %d skipped, %d invited, %d handed over",
		s.SID, accepted, skipped, len(failed), handedOver)

	if accepted > 0 {
		s.NotifyRecipients(inst)
	}
	for state := range kept {
		delete(tried, state) // the recovery run tries again
	}
	if err := s.clearBatchMarks(inst, tried); err != nil {
		return err
	}
	if len(failed) > 0 {
		return s.sendInvitations(inst, nil, failed)
	}
	return nil
}

// markedMembers returns the indexes of the marked members whose state is not
// in skip.
func (s *Sharing) markedMembers(skip map[string]bool) []int {
	var indexes []int
	for i := 1; i < len(s.Members) && i <= len(s.Credentials); i++ {
		if c := s.Credentials[i-1]; c.BatchPending && !skip[c.State] {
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
			if sh.Credentials[i].BatchPending && states[sh.Credentials[i].State] {
				sh.Credentials[i].BatchPending = false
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
// stack, with the checks of the recipient's routes that it skips. It returns
// true when the member is accepted on both sides, and false with no error when
// the batch has nothing to do for this member.
func (s *Sharing) acceptLocalMember(inst *instance.Instance, i int, code string, nbFiles int, directory orgContacts) (bool, error) {
	m := &s.Members[i]
	c := s.Credentials[i-1]
	// Ready without the mark cleared: a run stopped between the two sides.
	if m.Status != MemberStatusMailNotSent && m.Status != MemberStatusReady {
		return false, nil // revoked, or invited in another way meanwhile
	}
	// A blocked owner refuses the answers: its members take the HTTP path.
	if inst.CheckInstanceBlocked() {
		return false, errNotAcceptedByBatch
	}
	recipient := s.trustingLocalRecipient(m)
	if recipient == nil || recipient.CheckInstanceBlocked() || recipient.TOSDeadlineExpired() {
		return false, errNotAcceptedByBatch
	}
	if code == "" {
		return false, ErrInvalidSharing
	}

	r, err := s.invitation(inst, &s.Credentials[i-1], code)
	if err != nil {
		return false, err
	}
	r.NbFiles = nbFiles
	if err := r.createRequest(recipient, directory); err != nil {
		if errors.Is(err, ErrAlreadyAccepted) {
			return true, nil // the pair is complete
		}
		return false, err
	}
	if err := r.CreateDriveShortcut(recipient, false); err != nil {
		return false, err
	}

	// After CreateRequest, which takes the same lock when the request exists
	unlock, err := r.lockAcceptance(recipient)
	if err != nil {
		return false, err
	}
	defer unlock()
	if r.Active {
		return true, nil
	}
	if r.Owner || !r.Drive || len(r.Members) == 0 || r.Members[0].Instance != s.Members[0].Instance ||
		len(r.Credentials) != 1 || r.Credentials[0].State != c.State ||
		!IsTrustedMember(recipient, &r.Members[0]) {
		return false, errNotAcceptedByBatch // the request was replaced meanwhile
	}
	if c.Client != nil {
		if err := deleteFirstAnswerClient(recipient, &r.Members[0], c.Client.ClientID); err != nil {
			return false, err
		}
	}

	answer, err := r.prepareAnswer(recipient, c.State)
	if err != nil {
		return false, err
	}
	back, _, err := s.processAnswer(inst, answer)
	if err != nil {
		// Refused, so not saved by the owner: as on a 409 over HTTP
		if errors.Is(err, ErrAlreadyAccepted) {
			refused := &Credentials{InboundClientID: answer.Client.ClientID}
			if err := DeleteOAuthClient(recipient, &r.Members[0], refused); err != nil {
				recipient.Logger().WithNamespace("sharing").
					Warnf("Cannot delete the client of a refused answer: %s", err)
			}
		}
		return false, err
	}
	if err := r.saveResponse(recipient, answer.Client.ClientID, back.Credentials); err != nil {
		return false, err
	}
	return true, nil
}

// deleteFirstAnswerClient deletes on the recipient the client of a first
// answer, which the owner holds: a revocation would leave it. The answer gave
// its ID, so it is deleted only if it is this sharing's client for the owner.
func deleteFirstAnswerClient(recipient *instance.Instance, owner *Member, clientID string) error {
	cli, err := oauth.FindClient(recipient, clientID)
	if couchdb.IsNotFoundError(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if cli.ClientKind != "sharing" || cli.ClientURI != owner.Instance+"/" {
		return nil
	}
	return DeleteOAuthClient(recipient, owner, &Credentials{InboundClientID: clientID})
}
