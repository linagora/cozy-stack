package pointer

import (
	"errors"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

func runMemberEmail(t *testing.T, inst *instance.Instance) *fakePublisher {
	t.Helper()
	ctx, cancel := job.NewTaskContext(WorkerMemberEmail+"/0", &job.Job{JobID: "job", Domain: inst.Domain, WorkerType: WorkerMemberEmail}, inst)
	defer cancel()
	pub := &fakePublisher{}
	ctx.Publisher = pub
	require.NoError(t, workMemberEmail(ctx))
	return pub
}

func memberEmailJobs(t *testing.T, inst *instance.Instance) int {
	t.Helper()
	jobs, err := job.GetAllJobs(inst)
	require.NoError(t, err)
	n := 0
	for _, j := range jobs {
		if j.WorkerType == WorkerMemberEmail {
			n++
		}
	}
	return n
}

// Bob, a member of a drive of Alice on the same stack, changes his e-mail:
// the drive of Alice gives it to his entry, and tells it as one update with
// the former e-mail, traced. Run again, it tells nothing more.
func TestAMemberWhoChangesHerEmailIsToldToTheDrivesOfTheStack(t *testing.T) {
	alice := pointerInstance(t)
	withPointerSenders(t)
	bob := testutils.NewSetup(t, t.Name()+"bob").GetTestInstance()
	s, _ := ownedDrive(t, alice)
	s.Members[1].Instance = bob.PageURL("", nil)
	require.NoError(t, couchdb.UpdateDoc(alice, s))
	copied := &sharing.Sharing{SID: s.SID, Active: true, Drive: true, Members: []sharing.Member{
		{Status: sharing.MemberStatusOwner, Instance: alice.PageURL("", nil), Email: "alice@example.com"},
		{Status: sharing.MemberStatusReady, Instance: bob.PageURL("", nil), Email: "bob@example.com"},
	}}
	require.NoError(t, couchdb.CreateNamedDocWithDB(bob, copied))
	require.NoError(t, instance.SetEmail(bob, "bob@example.com"))
	require.Zero(t, memberEmailJobs(t, bob), "a first e-mail pushes no job")

	require.NoError(t, instance.SetEmail(bob, "bob@new.example"))
	require.Equal(t, 1, memberEmailJobs(t, bob), "the change of the e-mail pushes the job")
	runMemberEmail(t, bob)

	stored, err := sharing.FindSharing(alice, s.SID)
	require.NoError(t, err)
	require.Equal(t, "bob@new.example", stored.Members[1].Email)
	events := memberEvents(t, alice)
	require.Len(t, events, 1)
	require.Equal(t, rabbitmq.RoutingKeyDriveMemberUpdated, events[0].Type)
	require.Equal(t, "bob@new.example", events[0].Member.Email)
	require.Equal(t, "bob@example.com", events[0].Member.PreviousEmail)
	require.Equal(t, sharing.MemberStatusReady, events[0].Member.Status)
	var trace memberLoss
	require.NoError(t, couchdb.GetDoc(alice, consts.PointerSyncs, lossTraceID(events[0].ID), &trace))
	require.Equal(t, "bob@example.com", trace.Member.PreviousEmail, "a resent trace moves the row too")

	runMemberEmail(t, bob)
	require.Len(t, memberEvents(t, alice), 1)
}

// Alice owns a drive and is a member of a drive of Bob: both take her new
// e-mail in one job.
func TestAnOwnerWhoIsAMemberElsewhereChangesHerEmailInBoth(t *testing.T) {
	alice := pointerInstance(t)
	withPointerSenders(t)
	bob := testutils.NewSetup(t, t.Name()+"bob").GetTestInstance()
	owned, _ := ownedDrive(t, alice)
	theirs := &sharing.Sharing{Owner: true, Active: true, Drive: true, Description: "Bob's", Members: []sharing.Member{
		{Status: sharing.MemberStatusOwner, Instance: bob.PageURL("", nil), Email: "bob@example.com"},
		{Status: sharing.MemberStatusReady, Instance: alice.PageURL("", nil), Email: "alice@example.com"},
	}}
	require.NoError(t, couchdb.CreateDoc(bob, theirs))
	copied := &sharing.Sharing{SID: theirs.SID, Active: true, Drive: true, Members: theirs.Members}
	require.NoError(t, couchdb.CreateNamedDocWithDB(alice, copied))

	require.NoError(t, instance.SetEmail(alice, "alice@new.example"))
	runMemberEmail(t, alice)

	stored, err := sharing.FindSharing(alice, owned.SID)
	require.NoError(t, err)
	require.Equal(t, "alice@new.example", stored.Members[0].Email)
	stored, err = sharing.FindSharing(bob, theirs.SID)
	require.NoError(t, err)
	require.Equal(t, "alice@new.example", stored.Members[1].Email)
	require.Len(t, memberEvents(t, bob), 1)
}

// The job cannot be pushed, by a rate limit for example: it is stored to run
// in an hour, and the change of the e-mail goes on.
func TestAnEmailJobThatCannotBePushedRunsLater(t *testing.T) {
	alice := pointerInstance(t)
	refused := func(prefixer.Prefixer, *job.JobRequest) (*job.Job, error) {
		return nil, errors.New("refused")
	}
	require.NoError(t, pushMemberEmailWith(alice, refused))
	require.True(t, job.System().HasTrigger(alice, job.TriggerInfos{Type: "@in", WorkerType: WorkerMemberEmail, Arguments: memberEmailLater.String()}))
}

// A job that cannot take the lock of the instance, held by the previous one,
// runs again a minute later instead of failing.
func TestABusyEmailJobRunsAgainLater(t *testing.T) {
	alice := pointerInstance(t)
	require.NoError(t, runMemberEmailIn(alice, memberEmailBusy, errors.New("busy")))
	require.True(t, job.System().HasTrigger(alice, job.TriggerInfos{Type: "@in", WorkerType: WorkerMemberEmail, Arguments: memberEmailBusy.String()}))
}

// Two jobs of an instance never run at once: one waits for the lock the
// other holds.
func TestOneEmailJobOfAnInstanceRunsAtATime(t *testing.T) {
	alice := pointerInstance(t)
	mu := config.Lock().LongOperation(alice, "pointer/member-email")
	require.NoError(t, mu.Lock())
	done := make(chan error, 1)
	go func() {
		ctx, cancel := job.NewTaskContext(WorkerMemberEmail+"/0", &job.Job{JobID: "job", Domain: alice.Domain, WorkerType: WorkerMemberEmail}, alice)
		defer cancel()
		ctx.Publisher = &fakePublisher{}
		done <- workMemberEmail(ctx)
	}()
	select {
	case <-done:
		t.Fatal("the job ran while the lock was held")
	case <-time.After(200 * time.Millisecond):
	}
	mu.Unlock()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("the job did not run once the lock was released")
	}
}

// Bob changes his e-mail, but his instance is blocked, moved or being
// deleted: his drives keep the former e-mail.
func TestTheEmailJobOfAnInstanceOutOfServiceChangesNothing(t *testing.T) {
	for name, set := range map[string]func(*instance.Instance){
		"blocked":  func(i *instance.Instance) { i.Blocked = true },
		"moved":    func(i *instance.Instance) { i.Moved = true },
		"deleting": func(i *instance.Instance) { i.Deleting = true },
	} {
		t.Run(name, func(t *testing.T) {
			alice := pointerInstance(t)
			withPointerSenders(t)
			bob := testutils.NewSetup(t, t.Name()+"bob").GetTestInstance()
			s, _ := ownedDrive(t, alice)
			s.Members[1].Instance = bob.PageURL("", nil)
			require.NoError(t, couchdb.UpdateDoc(alice, s))
			copied := &sharing.Sharing{SID: s.SID, Active: true, Drive: true, Members: []sharing.Member{
				{Status: sharing.MemberStatusOwner, Instance: alice.PageURL("", nil), Email: "alice@example.com"},
				{Status: sharing.MemberStatusReady, Instance: bob.PageURL("", nil), Email: "bob@example.com"},
			}}
			require.NoError(t, couchdb.CreateNamedDocWithDB(bob, copied))
			require.NoError(t, instance.SetEmail(bob, "bob@new.example"))
			set(bob)
			require.NoError(t, instance.Update(bob))
			// The cleanup of the setup refuses to destroy an instance being deleted.
			t.Cleanup(func() {
				bob.Blocked, bob.Moved, bob.Deleting = false, false, false
				if err := instance.Update(bob); err != nil {
					t.Logf("%s is left in place: %s", bob.Domain, err)
				}
			})

			runMemberEmail(t, bob)
			stored, err := sharing.FindSharing(alice, s.SID)
			require.NoError(t, err)
			require.Equal(t, "bob@example.com", stored.Members[1].Email)
			require.Empty(t, memberEvents(t, alice))
		})
	}
}

// A stop after the trace and before the save of the drive: the row of the new
// e-mail is not there, so the trace is dropped unsent.
func TestAnEmailChangeStoppedBeforeTheSaveIsNotSent(t *testing.T) {
	alice := pointerInstance(t)
	withPointerSenders(t)
	s, _ := ownedDrive(t, alice)
	at := time.Now().UTC()
	moved := s.Members[1]
	moved.Email = "bob@new.example"
	require.NoError(t, traceMemberLoss(alice, s, sharing.MemberUpdated, moved, "bob@example.com", at))

	ctx, cancel := job.NewTaskContext(WorkerMemberLoss+"/0", &job.Job{JobID: "job", Domain: alice.Domain}, alice)
	defer cancel()
	pub := &fakePublisher{}
	ctx.Publisher = pub
	done, err := sendMemberLoss(ctx, lossTraceID(memberEventID(s.SID, &moved, sharing.MemberUpdated, at)))
	require.NoError(t, err)
	require.True(t, done)
	require.Empty(t, pub.requests)
}

// The change of the e-mail is saved but not sent, then her right changes, or
// her former address is invited again and told: her row is sent as it is
// now, with the former e-mail only while no row has it again.
func TestAnEmailChangeUnsentSendsTheRowOfNow(t *testing.T) {
	for name, tc := range map[string]struct {
		change   func(s *sharing.Sharing)
		previous string
	}{
		"her right changes": {func(s *sharing.Sharing) { s.Members[1].ReadOnly = !s.Members[1].ReadOnly }, "bob@example.com"},
		"her former address is back": {func(s *sharing.Sharing) {
			back := s.Members[1]
			back.Email = "bob@example.com"
			s.Members = append(s.Members, back)
			s.Credentials = append(s.Credentials, sharing.Credentials{})
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			alice := pointerInstance(t)
			withPointerSenders(t)
			s, _ := ownedDrive(t, alice)
			at := time.Now().UTC()
			moved := s.Members[1]
			moved.Email = "bob@new.example"
			require.NoError(t, traceMemberLoss(alice, s, sharing.MemberUpdated, moved, "bob@example.com", at))
			s.Members[1].Email = moved.Email
			tc.change(s)
			require.NoError(t, couchdb.UpdateDoc(alice, s))

			ctx, cancel := job.NewTaskContext(WorkerMemberLoss+"/0", &job.Job{JobID: "job", Domain: alice.Domain}, alice)
			defer cancel()
			pub := &fakePublisher{}
			ctx.Publisher = pub
			done, err := sendMemberLoss(ctx, lossTraceID(memberEventID(s.SID, &moved, sharing.MemberUpdated, at)))
			require.NoError(t, err)
			require.True(t, done)
			require.Len(t, pub.requests, 1)
			event := pub.requests[0].Payload.(rabbitmq.CloudEvent)
			require.Equal(t, rabbitmq.RoutingKeyDriveMemberUpdated, event.Type)
			data := event.Data.(*memberData)
			require.Equal(t, "bob@new.example", data.Email)
			require.Equal(t, s.Members[1].ReadOnly, data.ReadOnly)
			require.Equal(t, tc.previous, data.PreviousEmail)
		})
	}
}

// The change of the e-mail is saved but not sent, and the member leaves, or
// the drive goes, before the trace is sent again: the row of the new e-mail
// is gone, and the former e-mail, which only that update removed, is sent
// as removed.
func TestAnEmailChangeUnsentThenLostRemovesTheFormerEmail(t *testing.T) {
	for name, lose := range map[string]func(t *testing.T, inst *instance.Instance, s *sharing.Sharing){
		"the member leaves": func(t *testing.T, inst *instance.Instance, s *sharing.Sharing) {
			s.Members[1].Status = sharing.MemberStatusRevoked
			require.NoError(t, couchdb.UpdateDoc(inst, s))
		},
		"the drive goes": func(t *testing.T, inst *instance.Instance, s *sharing.Sharing) {
			require.NoError(t, couchdb.DeleteDoc(inst, s))
		},
	} {
		t.Run(name, func(t *testing.T) {
			alice := pointerInstance(t)
			withPointerSenders(t)
			s, _ := ownedDrive(t, alice)
			at := time.Now().UTC()
			moved := s.Members[1]
			moved.Email = "bob@new.example"
			require.NoError(t, traceMemberLoss(alice, s, sharing.MemberUpdated, moved, "bob@example.com", at))
			s.Members[1].Email = moved.Email
			require.NoError(t, couchdb.UpdateDoc(alice, s))
			lose(t, alice, s)

			ctx, cancel := job.NewTaskContext(WorkerMemberLoss+"/0", &job.Job{JobID: "job", Domain: alice.Domain}, alice)
			defer cancel()
			pub := &fakePublisher{}
			ctx.Publisher = pub
			id := lossTraceID(memberEventID(s.SID, &moved, sharing.MemberUpdated, at))
			done, err := sendMemberLoss(ctx, id)
			require.NoError(t, err)
			require.True(t, done)
			require.Len(t, pub.requests, 1)
			event := pub.requests[0].Payload.(rabbitmq.CloudEvent)
			require.Equal(t, rabbitmq.RoutingKeyDriveMemberRemoved, event.Type)
			data := event.Data.(*memberData)
			require.Equal(t, "bob@example.com", data.Email)
			require.Empty(t, data.PreviousEmail)
			require.Equal(t, sharing.MemberStatusRevoked, data.Status)
			require.Equal(t, moved.Instance, data.Member)
			former := sharing.Member{Instance: moved.Instance, Email: "bob@example.com"}
			require.Equal(t, memberEventID(s.SID, &former, sharing.MemberRemoved, at), event.ID, "under its own ID")
		})
	}
}

// Alice, the owner of a drive, changes her e-mail: the drive keeps it for its
// owner, and the side services read it from the state of the drive, never
// from a member event.
func TestTheOwnerOfADriveWhoChangesHerEmailPublishesItsState(t *testing.T) {
	alice := pointerInstance(t)
	withPointerSenders(t)
	s, root := ownedDrive(t, alice)
	require.NoError(t, instance.SetEmail(alice, "alice@new.example"))

	// Without a pointer of a sender, the drive takes it, untold.
	require.Empty(t, runMemberEmail(t, alice).requests)
	stored, err := sharing.FindSharing(alice, s.SID)
	require.NoError(t, err)
	require.Equal(t, "alice@new.example", stored.Members[0].Email)

	pointerFile(t, alice, root.ID(), "Plan.docs-note", "doc")
	published := runMemberEmail(t, alice).requests
	require.Len(t, published, 1)
	require.Equal(t, RoutingKeyDriveState, published[0].RoutingKey)
	state := published[0].Payload.(rabbitmq.CloudEvent).Data.(driveState)
	require.Equal(t, "alice@new.example", state.Members[0].Email)
	require.Equal(t, sharing.MemberStatusOwner, state.Members[0].Status)
	require.Empty(t, memberEvents(t, alice), "no member event for the owner")

	// Once the drive ends, its owner is told with the e-mail the drive took.
	stored, err = sharing.FindSharing(alice, s.SID)
	require.NoError(t, err)
	stored.Active = false
	require.NoError(t, couchdb.UpdateDoc(alice, stored))
	states, err := describeOf(t, alice, s.SID)
	require.NoError(t, err)
	require.Len(t, states, 1)
	require.NotNil(t, states[0].Owner)
	require.Equal(t, "alice@new.example", states[0].Owner.Email)
}
