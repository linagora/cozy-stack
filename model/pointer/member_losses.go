package pointer

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/gofrs/uuid/v5"
)

// A member of a drive who loses her access, or her writing, leaves a trace in
// the doctype only the stack reads, before the sharing changes: the event is
// sent again until RabbitMQ confirms it; back in the drive, her row is. The
// trace outlives the drive, which the revocation of its last member deletes.
const lossPrefix = "member-loss:"

// WorkerMemberLoss sends again the event of a trace: one trace for a one-shot
// trigger, every trace of the instance for the daily one.
const WorkerMemberLoss = "pointer-member-loss"

// The checks of a trace: 10 min after it, then twice as long each time, up to
// 4 h between two, with no end. Each daily pass logs the traces older than a
// day.
const (
	firstLossCheck = 10 * time.Minute
	lastLossCheck  = 4 * time.Hour
	lossLoggedFor  = 24 * time.Hour
)

type memberLoss struct {
	DocID   string     `json:"_id,omitempty"`
	DocRev  string     `json:"_rev,omitempty"`
	EventID string     `json:"event_id"`
	Type    string     `json:"type"`
	At      time.Time  `json:"at"`
	Member  memberData `json:"member"`
}

func (l *memberLoss) ID() string         { return l.DocID }
func (l *memberLoss) Rev() string        { return l.DocRev }
func (l *memberLoss) DocType() string    { return consts.PointerSyncs }
func (l *memberLoss) SetID(id string)    { l.DocID = id }
func (l *memberLoss) SetRev(rev string)  { l.DocRev = rev }
func (l *memberLoss) Clone() couchdb.Doc { c := *l; return &c }
func (l *memberLoss) message(at time.Time) *eventMessage {
	return &eventMessage{ID: l.EventID, Type: l.Type, Time: at, Member: &l.Member}
}

type lossCheck struct {
	// Trace is empty for the daily pass.
	Trace string        `json:"trace,omitempty"`
	Delay time.Duration `json:"delay,omitempty"`
}

func init() {
	sharing.WriteDriveMemberTrace = traceMemberLoss
	job.AddWorker(&job.WorkerConfig{
		WorkerType:  WorkerMemberLoss,
		Concurrency: runtime.NumCPU(),
		// A second try, as a check that cannot schedule the next one ends
		// its chain; the daily pass reads the trace again.
		MaxExecCount: 2,
		Reserved:     true,
		Timeout:      5 * time.Minute,
		WorkerFunc:   checkMemberLoss,
	})
}

// memberEventID is the stable ID of the event of a change of a member: a
// trace sends it again under the same ID. A removal told under several
// e-mails gets one ID per e-mail.
func memberEventID(sid string, m *sharing.Member, change sharing.MemberChange, at time.Time) string {
	name := strings.Join([]string{"member", sid, sharing.DriveMemberKey(m), strings.ToLower(m.Email), string(change), at.Format(time.RFC3339Nano)}, "\x00")
	return uuid.NewV5(pointerNamespace, name).String()
}

func lossTraceID(eventID string) string { return lossPrefix + eventID }

// traceMemberLoss writes the trace and its first check. A revocation on trash
// gives a partial instance: the trace goes on the whole one.
func traceMemberLoss(inst *instance.Instance, s *sharing.Sharing, change sharing.MemberChange, m sharing.Member, previous string, at time.Time) error {
	full, err := lifecycle.GetInstance(inst.Domain)
	if err != nil {
		return err
	}
	id := memberEventID(s.SID, &m, change, at)
	loss := &memberLoss{DocID: lossTraceID(id), EventID: id, Type: memberEventTypes[change], At: at,
		Member: memberDataOf(full, s, m)}
	loss.Member.PreviousEmail = previous
	if err := couchdb.CreateNamedDocWithDB(full, loss); err != nil && !couchdb.IsConflictError(err) {
		return err
	}
	// The trace is written: its check or the daily pass sends it again.
	log := full.Logger().WithNamespace("pointer")
	checkErr := scheduleLossCheck(full, lossCheck{Trace: loss.DocID, Delay: firstLossCheck})
	if err := ensureDailyLossPass(full); err != nil {
		if checkErr != nil {
			return checkErr
		}
		log.Errorf("Cannot store the daily pass of the member losses: %s", err)
	}
	if checkErr != nil {
		log.Errorf("Cannot check the member loss %s, left to the daily pass: %s", loss.DocID, checkErr)
	}
	return nil
}

func scheduleLossCheck(inst *instance.Instance, check lossCheck) error {
	raw, err := job.NewMessage(&check)
	if err != nil {
		return err
	}
	t, err := job.NewTrigger(inst, job.TriggerInfos{Type: "@in", WorkerType: WorkerMemberLoss, Arguments: check.Delay.String()}, raw)
	if err != nil {
		return err
	}
	return job.System().AddTrigger(t)
}

// ensureDailyLossPass stores the daily pass of the instance, once: it reads
// the traces again when a chain of checks broke.
func ensureDailyLossPass(inst *instance.Instance) error {
	sched := job.System()
	infos := job.TriggerInfos{Type: "@cron", WorkerType: WorkerMemberLoss}
	if sched.HasTrigger(inst, infos) {
		return nil
	}
	now := time.Now()
	infos.Arguments = fmt.Sprintf("0 %d %d * * *", now.Minute(), (now.Hour()+12)%24)
	raw, err := job.NewMessage(&lossCheck{})
	if err != nil {
		return err
	}
	t, err := job.NewTrigger(inst, infos, raw)
	if err != nil {
		return err
	}
	return sched.AddTrigger(t)
}

func checkMemberLoss(ctx *job.TaskContext) error {
	var check lossCheck
	if err := ctx.UnmarshalMessage(&check); err != nil {
		return err
	}
	inst := ctx.Instance
	if check.Trace == "" {
		return dailyLossPass(ctx)
	}
	done, err := sendMemberLoss(ctx, check.Trace)
	if done {
		return nil
	}
	check.Delay = min(2*check.Delay, lastLossCheck)
	if errs := scheduleLossCheck(inst, check); errs != nil {
		inst.Logger().WithNamespace("pointer").Errorf("Cannot check the member loss %s again: %s (%v)", check.Trace, errs, err)
		return errs
	}
	return nil
}

// dailyLossPass sends again every trace of the instance, and logs those older
// than a day. With no trace left, it deletes its trigger.
func dailyLossPass(ctx *job.TaskContext) error {
	inst := ctx.Instance
	left := false
	for start := lossPrefix; ; {
		var losses []*memberLoss
		req := &couchdb.AllDocsRequest{StartKey: start, EndKey: lossPrefix + "\uffff", Limit: 100}
		if err := couchdb.GetAllDocs(inst, consts.PointerSyncs, req, &losses); err != nil {
			return err
		}
		for _, loss := range losses {
			if !strings.HasPrefix(loss.DocID, lossPrefix) {
				continue
			}
			done, err := sendMemberLoss(ctx, loss.DocID)
			left = left || !done
			if !done && time.Since(loss.At) > lossLoggedFor {
				// The member stays out of the logs: only the drive is named.
				inst.Logger().WithNamespace("pointer").
					Errorf("A member change of drive %s is not sent since %s: %v", loss.Member.SharingID, loss.At.Format(time.RFC3339), err)
			}
		}
		if len(losses) < 100 {
			break
		}
		start = losses[len(losses)-1].DocID + "\x00"
	}
	if id, ok := ctx.TriggerID(); ok && !left {
		return dropDailyLossPass(inst, id)
	}
	return nil
}

// dropDailyLossPass deletes the daily pass, then reads the traces again: a
// trace written meanwhile, whose check saw the pass still there, stores it
// back.
func dropDailyLossPass(inst *instance.Instance, id string) error {
	if err := job.System().DeleteTrigger(inst, id); err != nil && !errors.Is(err, job.ErrNotFoundTrigger) {
		return err
	}
	var losses []*memberLoss
	req := &couchdb.AllDocsRequest{StartKey: lossPrefix, EndKey: lossPrefix + "\uffff", Limit: 1}
	if err := couchdb.GetAllDocs(inst, consts.PointerSyncs, req, &losses); err != nil {
		return err
	}
	if len(losses) > 0 {
		return ensureDailyLossPass(inst)
	}
	return nil
}

// sendMemberLoss sends the event of a trace again, and tells if the trace is
// done: sent, gone, or stale.
func sendMemberLoss(ctx *job.TaskContext, id string) (bool, error) {
	inst := ctx.Instance
	loss := &memberLoss{}
	err := couchdb.GetDoc(inst, consts.PointerSyncs, id, loss)
	if couchdb.IsNotFoundError(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	// Dated before the read of the drive, as a list of the drive is: a list
	// read before is older, a change saved after is newer.
	at := time.Now().UTC()
	s, err := sharing.FindSharing(inst, loss.Member.SharingID)
	if err != nil && !couchdb.IsNotFoundError(err) {
		return false, err
	}
	if err != nil {
		s = nil
	}
	msg := loss.message(at)
	stale := loss.staleIn(s)
	if loss.Member.PreviousEmail != "" {
		former := sharing.Member{Instance: loss.Member.Member, Email: loss.Member.PreviousEmail}
		var row sharing.Member
		formerBack, kept := false, false
		if s != nil {
			_, formerBack = s.DriveMemberRow(&former)
			row, kept = s.DriveMemberRow(&sharing.Member{Instance: loss.Member.Member, Email: loss.Member.Email})
		}
		switch {
		case formerBack && !kept:
			// The change of the e-mail failed after its trace.
			return true, dropMemberLoss(inst, id)
		case kept:
			// Her row as it is now. A former address invited again and told
			// since keeps its row: the update does not move it.
			data := memberDataOf(inst, s, row)
			if !formerBack {
				data.PreviousEmail = former.Email
			}
			msg = &eventMessage{ID: memberEventID(s.SID, &row, sharing.MemberUpdated, loss.At),
				Type: rabbitmq.RoutingKeyDriveMemberUpdated, Time: at, Member: &data}
		default:
			// The new row went since: the former e-mail, which only this
			// update removed, is sent as removed, under its own ID.
			data := loss.Member
			data.Email, data.PreviousEmail, data.Status = former.Email, "", sharing.MemberStatusRevoked
			msg = &eventMessage{ID: memberEventID(loss.Member.SharingID, &former, sharing.MemberRemoved, loss.At),
				Type: rabbitmq.RoutingKeyDriveMemberRemoved, Time: at, Member: &data}
		}
	} else if stale {
		row, back := sharing.Member{}, false
		if s != nil && loss.Type == rabbitmq.RoutingKeyDriveMemberRemoved {
			row, back = s.DriveMemberRow(&sharing.Member{Instance: loss.Member.Member, Email: loss.Member.Email})
		}
		if !back {
			return true, dropMemberLoss(inst, id)
		}
		// The invitation that brought her back may be lost too: her row is
		// sent instead, under its own ID.
		data := memberDataOf(inst, s, row)
		msg = &eventMessage{ID: memberEventID(s.SID, &row, sharing.MemberUpdated, loss.At),
			Type: rabbitmq.RoutingKeyDriveMemberUpdated, Time: at, Member: &data}
	}
	// Sent, or no RabbitMQ for the context: nobody would read it.
	if _, err := publishEvent(ctx, ctx.Publisher, inst, msg); err != nil && !errors.Is(err, rabbitmq.ErrManagerNotFound) {
		return false, err
	}
	return true, dropMemberLoss(inst, id)
}

// staleIn tells if the table of the drive no longer says what the trace
// says: the e-mail is back for a removal, or its row differs for an update,
// as when the operation failed after its trace. A drive gone (s is nil)
// keeps the removals only.
func (l *memberLoss) staleIn(s *sharing.Sharing) bool {
	removed := l.Type == rabbitmq.RoutingKeyDriveMemberRemoved
	if s == nil {
		return !removed
	}
	row, ok := s.DriveMemberRow(&sharing.Member{Instance: l.Member.Member, Email: l.Member.Email})
	if removed {
		return ok
	}
	return !ok || row.ReadOnly != l.Member.ReadOnly ||
		sharing.DriveMemberKey(&sharing.Member{Instance: row.Instance}) != sharing.DriveMemberKey(&sharing.Member{Instance: l.Member.Member})
}

// dropMemberLoss deletes a trace whose event is sent.
func dropMemberLoss(inst *instance.Instance, id string) error {
	loss := &memberLoss{}
	err := couchdb.GetDoc(inst, consts.PointerSyncs, id, loss)
	if couchdb.IsNotFoundError(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := couchdb.DeleteDoc(inst, loss); err != nil && !couchdb.IsNotFoundError(err) {
		return err
	}
	return nil
}
