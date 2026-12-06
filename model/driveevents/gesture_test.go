package driveevents_test

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/driveevents"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type told struct {
	typ  string
	file *driveevents.File
}

func gestureSetup(t *testing.T) (*instance.Instance, *[]told) {
	t.Helper()
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	var got []told
	t.Cleanup(driveevents.SetEmit(func(_ prefixer.Prefixer, eventType string, data any) {
		if f, ok := data.(*driveevents.File); ok {
			got = append(got, told{eventType, f})
		}
	}))
	return inst, &got
}

func gestureDrive(t *testing.T, inst *instance.Instance, name string) *vfs.DirDoc {
	t.Helper()
	root, err := vfs.MkdirAll(inst.VFS(), "/"+name)
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, &sharing.Sharing{
		SID: "drive-" + name, Drive: true, Active: true, Owner: true,
		Members: []sharing.Member{{Instance: "https://" + inst.Domain, Status: sharing.MemberStatusOwner}, {Instance: "https://bob.example", Status: sharing.MemberStatusReady}},
		Rules:   []sharing.Rule{{Title: name, DocType: consts.Files, Values: []string{root.ID()}}},
	}))
	return root
}

func gesturePointer(t *testing.T, inst *instance.Instance, dirID string) *vfs.FileDoc {
	t.Helper()
	doc, err := vfs.NewFileDoc("Plan.docs-note", dirID, 0, nil, "application/vnd.twake.docs", "", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	doc.Metadata = vfs.Metadata{"externalId": "doc-1"}
	f, err := inst.VFS().CreateFile(doc, nil)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	return doc
}

var byBob = vfs.Gesture{By: vfs.ByMember, Author: &vfs.Author{Instance: "https://bob.example", Email: "bob@example.net"}}

func assertByBob(t *testing.T, got []told, typ string) {
	t.Helper()
	require.Len(t, got, 1)
	assert.Equal(t, typ, got[0].typ)
	assert.Equal(t, vfs.ByMember, got[0].file.By)
	require.NotNil(t, got[0].file.Author)
	assert.Equal(t, "bob@example.net", got[0].file.Author.Email)
}

func TestTheGestureOnAFolderIsToldByItsPointers(t *testing.T) {
	inst, got := gestureSetup(t)
	fs := inst.VFS()
	a, b := gestureDrive(t, inst, "A"), gestureDrive(t, inst, "B")
	dir, err := vfs.Mkdir(fs, "/A/Sub", nil)
	require.NoError(t, err)
	gesturePointer(t, inst, dir.ID())

	*got = nil
	dir.MarkGesture(byBob)
	to := b.ID()
	dir, err = vfs.ModifyDirMetadata(fs, dir, &vfs.DocPatch{DirID: &to})
	require.NoError(t, err)
	assertByBob(t, *got, driveevents.FileMoved)

	*got = nil
	dir, err = fs.DirByID(dir.ID())
	require.NoError(t, err)
	dir.MarkGesture(byBob)
	dir, err = vfs.TrashDir(fs, dir)
	require.NoError(t, err)
	assertByBob(t, *got, driveevents.FileTrashed)

	*got = nil
	dir, err = fs.DirByID(dir.ID())
	require.NoError(t, err)
	dir.MarkGesture(byBob)
	dir, err = vfs.RestoreDir(fs, dir)
	require.NoError(t, err)
	assertByBob(t, *got, driveevents.FileRestored)

	// Nobody is named: nobody is told
	*got = nil
	dir, err = fs.DirByID(dir.ID())
	require.NoError(t, err)
	to = a.ID()
	_, err = vfs.ModifyDirMetadata(fs, dir, &vfs.DocPatch{DirID: &to})
	require.NoError(t, err)
	require.Len(t, *got, 1)
	assert.Empty(t, (*got)[0].file.By)
	assert.Nil(t, (*got)[0].file.Author)
}

func TestTheGestureOfAMoveToAnotherInstanceIsTold(t *testing.T) {
	inst, got := gestureSetup(t)
	dir, err := vfs.MkdirAll(inst.VFS(), "/Projects")
	require.NoError(t, err)
	doc := gesturePointer(t, inst, dir.ID())
	*got = nil
	doc.MarkGesture(byBob)
	doc.MarkMovedTo(vfs.FileRef{ID: "arrived", Instance: "bob.example"})
	require.NoError(t, inst.VFS().DestroyFile(doc))
	assertByBob(t, *got, driveevents.FileMoved)
}

func TestTheGestureOfANewDriveIsToldByItsPointers(t *testing.T) {
	inst, got := gestureSetup(t)
	dir, err := vfs.MkdirAll(inst.VFS(), "/Projects")
	require.NoError(t, err)
	gesturePointer(t, inst, dir.ID())
	*got = nil
	s, err := sharing.CreateDrive(inst, dir.ID(), "Projects", "")
	require.NoError(t, err)
	s.MarkGesture(byBob)
	_, err = s.Create(inst)
	require.NoError(t, err)
	assertByBob(t, *got, driveevents.FileMoved)
}

func TestTheRetryOfAMovedFolderKeepsItsGesture(t *testing.T) {
	inst, got := gestureSetup(t)
	if job.SystemUnsafe() == nil {
		workers, err := job.GetWorkersList()
		require.NoError(t, err)
		require.NoError(t, job.SystemStart(job.NewMemBroker(), job.NewMemScheduler(), workers))
	}
	gestureDrive(t, inst, "A")
	b := gestureDrive(t, inst, "B")
	dir, err := vfs.Mkdir(inst.VFS(), "/A/Sub", nil)
	require.NoError(t, err)
	gesturePointer(t, inst, dir.ID())
	*got = nil

	config.GetConfig().RabbitMQ.Enabled = true
	t.Cleanup(func() { config.GetConfig().RabbitMQ.Enabled = false })
	events := make(chan told, 4)
	t.Cleanup(driveevents.SetEmit(func(_ prefixer.Prefixer, eventType string, data any) {
		if f, ok := data.(*driveevents.File); ok {
			events <- told{eventType, f}
		}
	}))
	real := driveevents.DriveRoots
	t.Cleanup(func() { driveevents.DriveRoots = real })
	var failed atomic.Bool
	driveevents.DriveRoots = func(db prefixer.Prefixer) (map[string]string, error) {
		if failed.CompareAndSwap(false, true) {
			return nil, errors.New("couchdb is away")
		}
		return real(db)
	}
	to := b.ID()
	dir.MarkGesture(byBob)
	_, err = vfs.ModifyDirMetadata(inst.VFS(), dir, &vfs.DocPatch{DirID: &to})
	require.NoError(t, err)
	select {
	case e := <-events:
		assertByBob(t, []told{e}, driveevents.FileMoved)
	case <-time.After(30 * time.Second):
		t.Fatal("the job told nothing")
	}
}

func TestTheProofIsToldByTheEventOfACreation(t *testing.T) {
	inst, got := gestureSetup(t)
	dir, err := vfs.MkdirAll(inst.VFS(), "/Docs")
	require.NoError(t, err)
	doc, err := vfs.NewFileDoc("Plan.docs-note", dir.ID(), 0, nil, "application/vnd.twake.docs", "", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	doc.Metadata = vfs.Metadata{"externalId": "doc-1"}
	doc.MarkCreationProof("one")
	f, err := inst.VFS().CreateFile(doc, nil)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	require.Len(t, *got, 1)
	assert.Equal(t, "one", (*got)[0].file.CreationProof)

	*got = nil
	name := "B.docs-note"
	_, err = vfs.ModifyFileMetadata(inst.VFS(), doc, &vfs.DocPatch{Name: &name})
	require.NoError(t, err)
	require.Len(t, *got, 1)
	assert.Empty(t, (*got)[0].file.CreationProof)
}
