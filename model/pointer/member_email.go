package pointer

import (
	"errors"
	"runtime"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
)

// WorkerMemberEmail gives the new e-mail of an instance to the drives it owns
// or is a member of.
const WorkerMemberEmail = "pointer-member-email"

func init() {
	instance.OnEmailChanged = pushMemberEmail
	job.AddWorker(&job.WorkerConfig{
		WorkerType:   WorkerMemberEmail,
		Concurrency:  runtime.NumCPU(),
		MaxExecCount: 3,
		Reserved:     true,
		// Past a restart of the broker or a hiccup of CouchDB.
		RetryDelay: 10 * time.Second,
		Timeout:    5 * time.Minute,
		WorkerFunc: workMemberEmail,
	})
}

// pushMemberEmail pushes the job once the new e-mail of the instance is
// saved. The job reads the e-mail of the instance, so a job run twice, or
// after a newer change, gives the last one.
func pushMemberEmail(inst *instance.Instance) error {
	return pushMemberEmailWith(inst, job.System().PushJob)
}

const (
	// memberEmailLater is when a job that could not be pushed runs.
	memberEmailLater = time.Hour
	// memberEmailBusy is when a job runs again that found the previous one
	// still running.
	memberEmailBusy = time.Minute
)

// pushMemberEmailWith stores the job to run later when it cannot be pushed,
// by a rate limit for example.
func pushMemberEmailWith(inst *instance.Instance, push func(prefixer.Prefixer, *job.JobRequest) (*job.Job, error)) error {
	raw, err := job.NewMessage(struct{}{})
	if err != nil {
		return err
	}
	_, pushErr := push(inst, &job.JobRequest{WorkerType: WorkerMemberEmail, Message: raw})
	if pushErr == nil {
		return nil
	}
	if err := runMemberEmailIn(inst, memberEmailLater, pushErr); err != nil {
		return errors.Join(pushErr, err)
	}
	return nil
}

// runMemberEmailIn stores the job to run after delay, for the reason why.
func runMemberEmailIn(inst *instance.Instance, delay time.Duration, why error) error {
	raw, err := job.NewMessage(struct{}{})
	if err != nil {
		return err
	}
	t, err := job.NewTrigger(inst, job.TriggerInfos{Type: "@in", WorkerType: WorkerMemberEmail, Arguments: delay.String()}, raw)
	if err == nil {
		err = job.System().AddTrigger(t)
	}
	if err != nil {
		return err
	}
	inst.Logger().WithNamespace("pointer").Warnf("E-mail job run in %s: %s", delay, why)
	return nil
}

// workMemberEmail gives the e-mail of the instance to the owner of each drive
// it owns, and to its entries in each drive it is a member of whose owner is
// on this stack. A drive that fails does not stop the others: the job is
// tried again for all of them.
func workMemberEmail(ctx *job.TaskContext) error {
	// Two changes close together push two jobs: the last one read wins. A job
	// that waits too long for the previous one runs again later, so the last
	// e-mail is always given.
	mu := config.Lock().LongOperation(ctx.Instance, "pointer/member-email")
	if err := mu.Lock(); err != nil {
		return runMemberEmailIn(ctx.Instance, memberEmailBusy, err)
	}
	defer mu.Unlock()
	inst, err := lifecycle.GetInstance(ctx.Instance.Domain)
	if err != nil {
		return err
	}
	if inst.Email == "" || inst.Blocked || inst.Deleting || inst.Moved {
		return nil
	}
	gate := newPointersGate(inst)
	drives, err := sharing.ListDrives(inst)
	if couchdb.IsNoDatabaseError(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, s := range drives {
		if s.Owner {
			errs = append(errs, ownerEmailChanged(ctx, inst, gate, s.SID))
			continue
		}
		if len(s.Members) == 0 {
			continue
		}
		// shortcut: an owner on another stack keeps the former e-mail until a
		// member event can reach it there.
		owner := sharing.LocalInstanceFromURL(s.Members[0].Instance)
		if owner == nil {
			inst.Logger().WithNamespace("pointer").Infof("Drive %s keeps the former e-mail: its owner is on another stack", s.SID)
			continue
		}
		errs = append(errs, sharing.ChangeDriveMemberEmail(owner, s.SID, inst, inst.Email))
	}
	return errors.Join(errs...)
}

// ownerEmailChanged gives the e-mail to the owner of the drive, then
// publishes the state of the drive: the side services read its owner only
// there. A drive without a pointer of a sender is told nothing, as for
// describe.
// The state is published again on each try, changed or not: the job cannot
// tell which drives a failed try had told.
func ownerEmailChanged(ctx *job.TaskContext, inst *instance.Instance, gate *pointersGate, sid string) error {
	at := time.Now().UTC()
	s, err := sharing.ChangeDriveOwnerEmail(inst, sid, inst.Email)
	if err != nil || s == nil {
		return err
	}
	conf := config.GetConfig()
	if !conf.PointerMemberEvents || len(conf.PointerSenders) == 0 {
		return nil
	}
	holds, err := gate.holds(s)
	if err != nil || !holds {
		return err
	}
	// Every member: the limit is kept when a member is added.
	members, _ := driveStateMembers(inst, s.Members, len(s.Members))
	err = publishDriveState(ctx, ctx.Publisher, inst, s, members, at)
	if errors.Is(err, rabbitmq.ErrNotConfigured) || errors.Is(err, rabbitmq.ErrManagerNotFound) {
		return nil
	}
	return err
}
