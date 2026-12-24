package pointer

import (
	"errors"
	"testing"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/messaging"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

// A creation done in a drive revoked since is not done again on the fallback:
// the command instance recorded where it went.
func TestCreationInADriveRevokedSince(t *testing.T) {
	owner := pointerInstance(t)
	s, root := ownedDrive(t, owner)
	s.Members = append(s.Members, sharing.Member{Status: sharing.MemberStatusReady, Instance: "https://erin.example.net", Email: "erin@example.com"})
	require.NoError(t, couchdb.UpdateDoc(owner, s))
	home := testutils.NewSetup(t, t.Name()+"home").GetTestInstance()
	installPointerApp(t, home, "docsng", docsMime)

	body := batchOf(memberCreationOf(owner, "doc", root.ID(), "erin.example.net", home))
	require.NoError(t, deliver(body))
	require.Len(t, pointersOf(t, owner, "doc"), 1)
	s.Active = false
	require.NoError(t, couchdb.UpdateDoc(owner, s))
	require.NoError(t, deliver(body))
	require.Empty(t, pointersOf(t, home, "doc"), "no second pointer on the fallback")
}

// R2: a creation stopped between the record of its destination and the write
// of the file, then written elsewhere on a later delivery, records where it
// went: a next delivery finds it there, and makes no second pointer.
func TestACreationRecordsWhereItWentAfterAnInterruption(t *testing.T) {
	owner := pointerInstance(t)
	s, root := ownedDrive(t, owner)
	s.Members = append(s.Members, sharing.Member{Status: sharing.MemberStatusReady, Instance: "https://erin.example.net", Email: "erin@example.com"})
	require.NoError(t, couchdb.UpdateDoc(owner, s))
	home := testutils.NewSetup(t, t.Name()+"home").GetTestInstance()
	installPointerApp(t, home, "docsng", docsMime)
	// The record of the drive committed, its file did not.
	require.NoError(t, writePending(owner, owner, docsMime, "doc", "never-written", "docs-side-service", "proof-of-doc", s.SID))

	body := batchOf(memberCreationOf(owner, "doc", root.ID(), "erin.example.net", home))
	s.Active = false
	require.NoError(t, couchdb.UpdateDoc(owner, s))
	require.NoError(t, deliver(body))
	created := pointersOf(t, home, "doc")
	require.Len(t, created, 1, "written on the fallback")
	where, fileID, err := createdWhere(owner, docsMime, "doc")
	require.NoError(t, err)
	require.Equal(t, home.Domain, where)
	require.Equal(t, created[0].ID(), fileID)

	s.Active = true
	require.NoError(t, couchdb.UpdateDoc(owner, s))
	require.NoError(t, deliver(body))
	require.Empty(t, pointersOf(t, owner, "doc"), "no second pointer in the drive")
	require.Len(t, pointersOf(t, home, "doc"), 1)
}

// pendingChecks are the triggers that check the pending creations of the
// instance later.
func pendingChecks(t *testing.T, inst *instance.Instance) []job.Trigger {
	t.Helper()
	triggers, err := job.System().GetAllTriggers(inst)
	require.NoError(t, err)
	var checks []job.Trigger
	for _, tr := range triggers {
		if tr.Infos().WorkerType == WorkerPendingCreation {
			checks = append(checks, tr)
		}
	}
	return checks
}

// runCheck runs what a check trigger pushes, with the publisher given.
func runCheck(t *testing.T, inst *instance.Instance, tr job.Trigger, pub messaging.Publisher) {
	t.Helper()
	require.NoError(t, job.System().DeleteTrigger(inst, tr.ID()))
	ctx, cancel := job.NewTaskContext(WorkerPendingCreation+"/0", &job.Job{JobID: "check", Domain: inst.Domain, Message: tr.Infos().Message}, inst)
	defer cancel()
	ctx.Publisher = pub
	require.NoError(t, checkPending(ctx))
}

// R1: once the command is acked, a creation whose job never sent its event
// is published by a check the stack scheduled with the pending record, with
// no other delivery of the command; the record goes once the event is sent.
func TestAPendingCreationIsSentWithoutAnotherDelivery(t *testing.T) {
	inst := pointerInstance(t)
	dir, err := EnsureFolder(inst, "docsng")
	require.NoError(t, err)
	require.NoError(t, deliver(batchOf(creationOf(inst, "doc", dir.ID()))))
	file := livePointer(t, inst, "doc")
	checks := pendingChecks(t, inst)
	require.Len(t, checks, 1, "a check is scheduled with the record")

	// The job of the event is lost; the broker is away at the first check.
	runCheck(t, inst, checks[0], publisherFunc(func(messaging.PublishRequest) error { return rabbitmq.ErrNotConfigured }))
	var pending couchdb.JSONDoc
	require.NoError(t, couchdb.GetDoc(inst, consts.PointerSyncs, pendingID(file.ID()), &pending), "still pending")
	checks = pendingChecks(t, inst)
	require.Len(t, checks, 1, "checked again later")

	var sent []messaging.PublishRequest
	runCheck(t, inst, checks[0], publisherFunc(func(req messaging.PublishRequest) error {
		sent = append(sent, req)
		return nil
	}))
	require.Len(t, sent, 1)
	event := sent[0].Payload.(rabbitmq.CloudEvent)
	require.Equal(t, createdEventID(file.ID()), event.ID)
	require.Equal(t, rabbitmq.RoutingKeyDriveFileCreated, event.Type)
	require.True(t, couchdb.IsNotFoundError(couchdb.GetDoc(inst, consts.PointerSyncs, pendingID(file.ID()), &pending)), "dropped once sent")
	require.Empty(t, pendingChecks(t, inst))
}

// R1: the record of a creation whose file was never written goes at its
// check, with nothing published.
func TestTheCheckOfACreationWithoutItsFileDropsTheRecord(t *testing.T) {
	inst := pointerInstance(t)
	require.NoError(t, writePending(inst, inst, docsMime, "doc", "never-written", "docs-side-service", "proof-of-doc", ""))
	checks := pendingChecks(t, inst)
	require.Len(t, checks, 1)
	runCheck(t, inst, checks[0], publisherFunc(func(messaging.PublishRequest) error {
		t.Error("nothing to publish")
		return nil
	}))
	var pending couchdb.JSONDoc
	require.True(t, couchdb.IsNotFoundError(couchdb.GetDoc(inst, consts.PointerSyncs, pendingID("never-written"), &pending)))
	require.Empty(t, pendingChecks(t, inst))
}

// The job that sends the event of a creation drops its record, so a later
// delivery publishes nothing; a failed send keeps it.
func TestTheJobThatSendsACreationDropsItsRecord(t *testing.T) {
	inst := pointerInstance(t)
	dir, err := EnsureFolder(inst, "docsng")
	require.NoError(t, err)
	body := batchOf(creationOf(inst, "doc", dir.ID()))
	require.NoError(t, deliver(body))
	file := livePointer(t, inst, "doc")
	events := createdEvents(t, inst)
	require.Len(t, events, 1)
	run := func(pub messaging.Publisher) error {
		raw, err := job.NewMessage(&events[0])
		require.NoError(t, err)
		ctx, cancel := job.NewTaskContext(WorkerEvents+"/0", &job.Job{JobID: "job", Domain: inst.Domain, Message: raw}, inst)
		defer cancel()
		ctx.Publisher = pub
		return workEvent(ctx)
	}
	var pending couchdb.JSONDoc

	require.Error(t, run(publisherFunc(func(messaging.PublishRequest) error { return errors.New("broker down") })))
	require.NoError(t, couchdb.GetDoc(inst, consts.PointerSyncs, pendingID(file.ID()), &pending), "kept after a failed send")

	require.NoError(t, run(publisherFunc(func(messaging.PublishRequest) error { return nil })))
	require.True(t, couchdb.IsNotFoundError(couchdb.GetDoc(inst, consts.PointerSyncs, pendingID(file.ID()), &pending)), "dropped once sent")
	require.NoError(t, deliver(body))
	require.Len(t, createdEvents(t, inst), 1, "a later delivery publishes nothing")
}

// A personal folder shared by a sharing is not used, as for any personal
// pointer: the pointer goes to the folder of the app.
func TestACreationInASharedPersonalFolderGoesToTheAppFolder(t *testing.T) {
	inst := pointerInstance(t)
	shared, err := vfs.Mkdir(inst.VFS(), "/Shared", nil)
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Description: "Shared",
		Rules: []sharing.Rule{{Title: "Shared", DocType: consts.Files, Values: []string{shared.ID()}}}}))

	require.NoError(t, deliver(batchOf(creationOf(inst, "doc", shared.ID()))))
	file := livePointer(t, inst, "doc")
	require.Equal(t, "/Docs/Plan.docs-note", pathOf(t, inst, file))
}

// Without RabbitMQ, the event of a creation is not sent: it stays pending.
func TestACreationStaysPendingWithoutRabbitMQ(t *testing.T) {
	inst := pointerInstance(t)
	dir, err := EnsureFolder(inst, "docsng")
	require.NoError(t, err)
	require.NoError(t, deliver(batchOf(creationOf(inst, "doc", dir.ID()))))
	file := livePointer(t, inst, "doc")
	events := createdEvents(t, inst)
	require.Len(t, events, 1)

	raw, err := job.NewMessage(&events[0])
	require.NoError(t, err)
	ctx, cancel := job.NewTaskContext(WorkerEvents+"/0", &job.Job{JobID: "job", Domain: inst.Domain, Message: raw}, inst)
	defer cancel()
	ctx.Publisher = publisherFunc(func(messaging.PublishRequest) error { return rabbitmq.ErrNotConfigured })
	require.NoError(t, workEvent(ctx))
	var pending couchdb.JSONDoc
	require.NoError(t, couchdb.GetDoc(inst, consts.PointerSyncs, pendingID(file.ID()), &pending), "still pending")
}
