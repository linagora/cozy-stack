package pointer

import (
	"testing"

	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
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
