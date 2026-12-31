package pointer

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/client/auth"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/stretchr/testify/require"
)

func memberLosses(t *testing.T, inst *instance.Instance) []*memberLoss {
	t.Helper()
	var docs []*memberLoss
	req := &couchdb.AllDocsRequest{StartKey: lossPrefix, EndKey: lossPrefix + "\uffff"}
	require.NoError(t, couchdb.GetAllDocs(inst, consts.PointerSyncs, req, &docs))
	var losses []*memberLoss
	for _, d := range docs {
		if strings.HasPrefix(d.DocID, lossPrefix) {
			losses = append(losses, d)
		}
	}
	return losses
}

// runJob runs a job of the worker on the instance, publishing to pub.
func runJob(t *testing.T, inst *instance.Instance, worker string, msg interface{}, pub *fakePublisher, fn job.WorkerFunc) error {
	t.Helper()
	raw, err := job.NewMessage(msg)
	require.NoError(t, err)
	ctx, cancel := job.NewTaskContext(worker+"/0", &job.Job{JobID: "job", Domain: inst.Domain, Message: raw}, inst)
	defer cancel()
	ctx.Publisher = pub
	return fn(ctx)
}

func sentTypes(pub *fakePublisher) []string {
	var types []string
	for _, r := range pub.requests {
		types = append(types, r.Payload.(rabbitmq.CloudEvent).Type)
	}
	return types
}

// A revocation leaves its trace first; the job that sends the event drops it.
func TestARevocationLeavesATraceUntilItsEventIsSent(t *testing.T) {
	inst, s, events := drivePointerSharing(t)
	require.NoError(t, s.RevokeMember(inst, 1))
	losses := memberLosses(t, inst)
	require.Len(t, losses, 1)
	require.Equal(t, rabbitmq.RoutingKeyDriveMemberRemoved, losses[0].Type)
	pushed := events()
	require.Len(t, pushed, 1)
	require.Equal(t, losses[0].EventID, pushed[0].ID)
	require.Equal(t, losses[0].DocID, lossTraceID(pushed[0].ID))

	pub := &fakePublisher{}
	require.NoError(t, runJob(t, inst, WorkerEvents, &pushed[0], pub, workEvent))
	require.Len(t, pub.requests, 1)
	require.Empty(t, memberLosses(t, inst), "sent: the trace goes")
	require.True(t, job.System().HasTrigger(inst, job.TriggerInfos{Type: "@cron", WorkerType: WorkerMemberLoss}), "the daily pass is stored")
}

// The job of the event is lost: its check sends it again, with the same ID
// and dated anew, and drops the trace.
func TestALostRemovalIsSentAgainByItsCheck(t *testing.T) {
	inst, s, events := drivePointerSharing(t)
	require.NoError(t, s.RevokeMember(inst, 1))
	pushed := events()
	require.Len(t, pushed, 1)
	loss := memberLosses(t, inst)[0]

	down := &fakePublisher{errs: []error{rabbitmq.ErrPublishReturned}}
	require.NoError(t, runJob(t, inst, WorkerMemberLoss, &lossCheck{Trace: loss.DocID, Delay: firstLossCheck}, down, checkMemberLoss))
	require.Len(t, memberLosses(t, inst), 1, "not sent: kept, and checked again")

	pub := &fakePublisher{}
	require.NoError(t, runJob(t, inst, WorkerMemberLoss, &lossCheck{Trace: loss.DocID, Delay: lastLossCheck}, pub, checkMemberLoss))
	require.Len(t, pub.requests, 1)
	event := pub.requests[0].Payload.(rabbitmq.CloudEvent)
	require.Equal(t, pushed[0].ID, event.ID)
	require.True(t, event.Time.After(pushed[0].Time))
	require.Equal(t, rabbitmq.RoutingKeyDriveMemberRemoved, event.Type)
	require.Empty(t, memberLosses(t, inst))
}

// A revocation that changes two e-mails gets a trace and an ID for each.
func TestARemovalUnderTwoEmailsIsTracedTwice(t *testing.T) {
	inst, s, events := drivePointerSharing(t)
	s.Members[1].ReadOnly = false
	s.Members = append(s.Members, sharing.Member{Status: sharing.MemberStatusReady, Instance: "https://bob.example.net", Email: "bob@work.example.com", ReadOnly: true})
	require.NoError(t, couchdb.UpdateDoc(inst, s))
	require.NoError(t, s.RevokeMember(inst, 1))
	pushed := events()
	require.Len(t, pushed, 2)
	require.NotEqual(t, pushed[0].ID, pushed[1].ID)
	require.ElementsMatch(t, []string{"bob@example.com", "bob@work.example.com"}, []string{pushed[0].Member.Email, pushed[1].Member.Email})
	require.Len(t, memberLosses(t, inst), 2)
}

// A writer removed, then invited back read-only: the services may have
// missed both, so the stale removal sends her current row instead.
func TestARemovalWhoseMemberIsBackSendsHerRow(t *testing.T) {
	inst, s, _ := drivePointerSharing(t)
	s.Members[1].ReadOnly = false
	require.NoError(t, couchdb.UpdateDoc(inst, s))
	require.NoError(t, s.RevokeMember(inst, 1))
	loss := memberLosses(t, inst)[0]
	again, err := sharing.FindSharing(inst, s.SID)
	require.NoError(t, err)
	again.Members = append(again.Members, sharing.Member{Status: sharing.MemberStatusReady, Instance: "https://bob.example.net", Email: "bob@example.com", ReadOnly: true})
	require.NoError(t, couchdb.UpdateDoc(inst, again))

	pub := &fakePublisher{}
	before := time.Now().UTC()
	require.NoError(t, runJob(t, inst, WorkerMemberLoss, &lossCheck{Trace: loss.DocID, Delay: firstLossCheck}, pub, checkMemberLoss))
	require.Len(t, pub.requests, 1, "bob is back")
	event := pub.requests[0].Payload.(rabbitmq.CloudEvent)
	require.Equal(t, rabbitmq.RoutingKeyDriveMemberUpdated, event.Type)
	require.NotEqual(t, loss.EventID, event.ID)
	require.False(t, event.Time.Before(before), "dated before the read of the drive, after the invitation")
	row := event.Data.(*memberData)
	require.Equal(t, "bob@example.com", row.Email)
	require.True(t, row.ReadOnly)
	require.Equal(t, sharing.MemberStatusReady, row.Status)
	require.Empty(t, memberLosses(t, inst))
}

// daveAt gives Dave, ready and writing, an instance: without one, he is out
// of the list of the drive and his right is never told.
func daveAt(t *testing.T, inst *instance.Instance, s *sharing.Sharing) {
	t.Helper()
	s.Members[3].Instance = "https://dave.example.net"
	require.NoError(t, couchdb.UpdateDoc(inst, s))
}

// A right lowered is traced before the recipient is told; when that fails,
// the member still writes and the trace is not sent.
func TestALoweredRightThatFailedIsNotSent(t *testing.T) {
	inst, s, events := drivePointerSharing(t)
	daveAt(t, inst, s)
	require.Error(t, s.AddReadOnlyFlag(inst, 3), "dave's instance cannot be told")
	require.Empty(t, events())
	losses := memberLosses(t, inst)
	require.Len(t, losses, 1)
	require.Equal(t, rabbitmq.RoutingKeyDriveMemberUpdated, losses[0].Type)

	pub := &fakePublisher{}
	require.NoError(t, runJob(t, inst, WorkerMemberLoss, &lossCheck{Trace: losses[0].DocID, Delay: firstLossCheck}, pub, checkMemberLoss))
	require.Empty(t, pub.requests, "dave still writes")
	require.Empty(t, memberLosses(t, inst))
}

// The daily pass sends every trace again, the one of a drive gone too.
func TestTheDailyPassSendsEveryTraceAgain(t *testing.T) {
	inst, s, _ := drivePointerSharing(t)
	require.NoError(t, s.RevokeMember(inst, 1))
	gone, err := sharing.FindSharing(inst, s.SID)
	require.NoError(t, err)
	require.NoError(t, couchdb.DeleteDoc(inst, gone))

	down := &fakePublisher{errs: []error{rabbitmq.ErrPublishReturned}}
	require.NoError(t, runDailyPass(t, inst, down))
	require.Len(t, memberLosses(t, inst), 1)
	require.True(t, hasDailyPass(inst), "a trace is left: the pass stays")

	pub := &fakePublisher{}
	require.NoError(t, runDailyPass(t, inst, pub))
	require.Equal(t, []string{rabbitmq.RoutingKeyDriveMemberRemoved}, sentTypes(pub))
	require.Empty(t, memberLosses(t, inst))
	require.False(t, hasDailyPass(inst), "no trace left: the pass goes")
}

func hasDailyPass(inst *instance.Instance) bool {
	return job.System().HasTrigger(inst, job.TriggerInfos{Type: "@cron", WorkerType: WorkerMemberLoss})
}

// runDailyPass runs the job of the daily pass of the instance, from its
// trigger.
func runDailyPass(t *testing.T, inst *instance.Instance, pub *fakePublisher) error {
	t.Helper()
	triggers, err := job.System().GetAllTriggers(inst)
	require.NoError(t, err)
	var id string
	for _, tr := range triggers {
		if infos := tr.Infos(); infos.Type == "@cron" && infos.WorkerType == WorkerMemberLoss {
			id = tr.ID()
		}
	}
	require.NotEmpty(t, id)
	raw, err := job.NewMessage(&lossCheck{})
	require.NoError(t, err)
	ctx, cancel := job.NewTaskContext(WorkerMemberLoss+"/0", &job.Job{JobID: "job", Domain: inst.Domain, Message: raw, TriggerID: id}, inst)
	defer cancel()
	ctx.Publisher = pub
	return checkMemberLoss(ctx)
}

// lossChecksIn are the delays of the checks stored for the trace.
func lossChecksIn(t *testing.T, inst *instance.Instance, trace string) []time.Duration {
	t.Helper()
	triggers, err := job.System().GetAllTriggers(inst)
	require.NoError(t, err)
	var delays []time.Duration
	for _, tr := range triggers {
		infos := tr.Infos()
		var check lossCheck
		if infos.Type != "@in" || infos.WorkerType != WorkerMemberLoss || json.Unmarshal(infos.Message, &check) != nil || check.Trace != trace {
			continue
		}
		delays = append(delays, check.Delay)
	}
	return delays
}

// A check that cannot send stores the next one, twice as late, up to 4 h.
func TestAFailedCheckStoresTheNextOne(t *testing.T) {
	inst, s, _ := drivePointerSharing(t)
	require.NoError(t, s.RevokeMember(inst, 1))
	loss := memberLosses(t, inst)[0]
	require.Equal(t, []time.Duration{firstLossCheck}, lossChecksIn(t, inst, loss.DocID))

	for _, delays := range [][2]time.Duration{{firstLossCheck, 2 * firstLossCheck}, {3 * time.Hour, lastLossCheck}, {lastLossCheck, lastLossCheck}} {
		down := &fakePublisher{errs: []error{rabbitmq.ErrPublishReturned}}
		require.NoError(t, runJob(t, inst, WorkerMemberLoss, &lossCheck{Trace: loss.DocID, Delay: delays[0]}, down, checkMemberLoss))
		require.Contains(t, lossChecksIn(t, inst, loss.DocID), delays[1], "after %s", delays[0])
	}
}

// A trace that cannot be written fails each caller, and the sharing in
// CouchDB keeps the member.
func TestEachCallerFailsWhenTheTraceCannotBeWritten(t *testing.T) {
	down := errors.New("couchdb is down")
	for name, call := range map[string]func(*instance.Instance, *sharing.Sharing) error{
		"RevokeMember":    func(inst *instance.Instance, s *sharing.Sharing) error { return s.RevokeMember(inst, 1) },
		"AddReadOnlyFlag": func(inst *instance.Instance, s *sharing.Sharing) error { return s.AddReadOnlyFlag(inst, 3) },
		"RevokeRecipientByNotification": func(inst *instance.Instance, s *sharing.Sharing) error {
			return s.RevokeRecipientByNotification(inst, &s.Members[1])
		},
	} {
		t.Run(name, func(t *testing.T) {
			inst, s, events := drivePointerSharing(t)
			daveAt(t, inst, s)
			write := sharing.WriteDriveMemberTrace
			sharing.WriteDriveMemberTrace = func(*instance.Instance, *sharing.Sharing, sharing.MemberChange, sharing.Member, string, time.Time) error {
				return down
			}
			t.Cleanup(func() { sharing.WriteDriveMemberTrace = write })

			require.ErrorIs(t, call(inst, s), down)
			saved, err := sharing.FindSharing(inst, s.SID)
			require.NoError(t, err)
			require.Equal(t, sharing.MemberStatusReady, saved.Members[1].Status)
			require.False(t, saved.Members[3].ReadOnly)
			require.Empty(t, events())
		})
	}
}

// Two revocations at the same time of the two entries of one person: the
// one that saves second reads the sharing again, and tells the removals.
func TestOverlappingRevocationsTellTheRemovals(t *testing.T) {
	inst, s, events := drivePointerSharing(t)
	s.Members = append(s.Members, sharing.Member{Status: sharing.MemberStatusReady, Instance: "https://bob.example.net", Email: "bob@work.example.com", ReadOnly: true})
	s.Credentials = append(s.Credentials, sharing.Credentials{AccessToken: &auth.AccessToken{}})
	require.NoError(t, couchdb.UpdateDoc(inst, s))
	first, err := sharing.FindSharing(inst, s.SID)
	require.NoError(t, err)
	second, err := sharing.FindSharing(inst, s.SID)
	require.NoError(t, err)

	require.NoError(t, first.RevokeMember(inst, 1))
	require.NoError(t, second.RevokeMember(inst, 4))

	var removed []string
	for _, e := range events() {
		if e.Type == rabbitmq.RoutingKeyDriveMemberRemoved {
			removed = append(removed, e.Member.Email)
		}
	}
	require.ElementsMatch(t, []string{"bob@example.com", "bob@work.example.com"}, removed)

	// The update traced by the first, read before the second, is stale; the
	// removal traced on the old copy of the second is sent too, once more.
	pub := &fakePublisher{}
	for _, loss := range memberLosses(t, inst) {
		require.NoError(t, runJob(t, inst, WorkerMemberLoss, &lossCheck{Trace: loss.DocID, Delay: firstLossCheck}, pub, checkMemberLoss))
	}
	require.ElementsMatch(t, []string{rabbitmq.RoutingKeyDriveMemberRemoved, rabbitmq.RoutingKeyDriveMemberRemoved, rabbitmq.RoutingKeyDriveMemberRemoved}, sentTypes(pub))
}

// Without RabbitMQ for the context, nobody reads the events: the trace goes.
func TestATraceWithoutRabbitMQGoes(t *testing.T) {
	inst, s, _ := drivePointerSharing(t)
	require.NoError(t, s.RevokeMember(inst, 1))
	loss := memberLosses(t, inst)[0]
	none := &fakePublisher{errs: []error{rabbitmq.ErrManagerNotFound}}
	require.NoError(t, runJob(t, inst, WorkerMemberLoss, &lossCheck{Trace: loss.DocID, Delay: firstLossCheck}, none, checkMemberLoss))
	require.Empty(t, memberLosses(t, inst))
}
