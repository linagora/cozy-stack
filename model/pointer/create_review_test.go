package pointer

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

// R1: the pointer is committed, the job of its event is not: the next delivery
// publishes it, once, under the same event ID.
func TestCreationEventAfterALostJob(t *testing.T) {
	inst := pointerInstance(t)
	projects, err := vfs.Mkdir(inst.VFS(), "/Projects", nil)
	require.NoError(t, err)
	body := batchOf(creationOf(inst, "doc", projects.ID()))
	lost := errors.New("stopped before the job")
	pushJob = func(*instance.Instance, *job.JobRequest) (*job.Job, error) { return nil, lost }
	require.ErrorIs(t, deliver(body), lost)
	pushJob = func(inst *instance.Instance, req *job.JobRequest) (*job.Job, error) {
		return job.System().PushJob(inst, req)
	}
	t.Cleanup(func() {
		pushJob = func(inst *instance.Instance, req *job.JobRequest) (*job.Job, error) {
			return job.System().PushJob(inst, req)
		}
	})
	file := livePointer(t, inst, "doc")
	require.Empty(t, createdEvents(t, inst))

	require.NoError(t, deliver(body))
	again := livePointer(t, inst, "doc")
	require.Equal(t, file.ID(), again.ID())
	require.Equal(t, file.Rev(), again.Rev(), "the pointer is not written again")
	events := createdEvents(t, inst)
	require.Len(t, events, 1)
	require.Equal(t, "proof-of-doc", events[0].Data.CreationProof)
	require.Equal(t, createdEventID(file.ID()), events[0].ID, "an ID the side service can recognize")

	// Sent (the job drops the record): nothing more.
	require.NoError(t, sentPending(inst, file.ID()))
	require.NoError(t, deliver(body))
	require.Len(t, createdEvents(t, inst), 1)
}

// R2: a creation done in the drive is not done again on the fallback when
// the member lost her right to write, nor the reverse.
func TestCreationIsNotDoneTwiceAcrossDestinations(t *testing.T) {
	owner := pointerInstance(t)
	s, root := ownedDrive(t, owner)
	s.Members = append(s.Members, sharing.Member{Status: sharing.MemberStatusReady, Instance: "https://erin.example.net", Email: "erin@example.com"})
	require.NoError(t, couchdb.UpdateDoc(owner, s))
	home := testutils.NewSetup(t, t.Name()+"home").GetTestInstance()
	installPointerApp(t, home, "docsng", docsMime)

	inDrive := batchOf(memberCreationOf(owner, "doc", root.ID(), "erin.example.net", home))
	require.NoError(t, deliver(inDrive))
	require.Len(t, pointersOf(t, owner, "doc"), 1)
	s.Members[len(s.Members)-1].ReadOnly = true
	require.NoError(t, couchdb.UpdateDoc(owner, s))
	require.NoError(t, deliver(inDrive))
	require.Empty(t, pointersOf(t, home, "doc"), "no second pointer on the fallback")

	// The reverse: on the fallback first, then she may write.
	onFallback := batchOf(memberCreationOf(owner, "other", root.ID(), "erin.example.net", home))
	require.NoError(t, deliver(onFallback))
	require.Len(t, pointersOf(t, home, "other"), 1)
	s.Members[len(s.Members)-1].ReadOnly = false
	require.NoError(t, couchdb.UpdateDoc(owner, s))
	require.NoError(t, deliver(onFallback))
	require.Empty(t, pointersOf(t, owner, "other"), "no second pointer in the drive")
}

// R4: a creation read before the last sync of the instance creates nothing.
func TestCreationOlderThanTheLastSync(t *testing.T) {
	inst := pointerInstance(t)
	projects, err := vfs.Mkdir(inst.VFS(), "/Projects", nil)
	require.NoError(t, err)
	at, err := time.Parse(time.RFC3339, creationAsOf)
	require.NoError(t, err)
	require.NoError(t, writeSyncMark(inst, docsMime, at.Add(time.Minute)))
	require.NoError(t, deliver(batchOf(creationOf(inst, "doc", projects.ID()))))
	require.Empty(t, pointersOf(t, inst, "doc"))
	require.Empty(t, createdEvents(t, inst))
}

// R5: in two nested drives, the event names the drive whose root is the
// closest to the folder.
func TestCreationInNestedDrives(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	_, outer := ownedDrive(t, inst)
	inner, err := vfs.Mkdir(fs, "/Team/Inner", nil)
	require.NoError(t, err)
	innerDrive := &sharing.Sharing{Owner: true, Active: true, Drive: true, Description: "Inner",
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{inner.ID()}}}}
	require.NoError(t, couchdb.CreateDoc(inst, innerDrive))
	folder, err := vfs.Mkdir(fs, "/Team/Inner/Folder", nil)
	require.NoError(t, err)

	require.NoError(t, deliver(batchOf(creationOf(inst, "doc", folder.ID()))))
	events := createdEvents(t, inst)
	require.Len(t, events, 1)
	data := publishedData(t, inst, events[0])
	require.Equal(t, innerDrive.SID, data["drive_id"], fmt.Sprintf("not the outer drive of %s", outer.ID()))
	require.Equal(t, "Inner", data["drive_name"])
}
