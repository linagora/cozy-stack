package pointer

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/stretchr/testify/require"
)

// #5749 R3: when the removal of a second file sees a newer mark, the sync
// stops at once: the storage of the kept pointer is not completed after the
// stop.
func TestASyncOvertakenDuringTheRemovalOfASecondFileStopsAtOnce(t *testing.T) {
	inst := pointerInstance(t)
	half := halfCreated(t, inst, "aaaa-half", consts.RootDirID)
	half.CreatedAt = time.Now().Add(-time.Hour)
	require.NoError(t, couchdb.UpdateDoc(inst, half))
	pointerFile(t, inst, consts.RootDirID, "Plan (2).docs-note", "doc")
	asOf := time.Now().UTC()
	reads := 0
	readMarkOfSync = func(inst *instance.Instance, mime string) (time.Time, error) {
		reads++
		if reads > 1 {
			return asOf.Add(time.Minute), nil
		}
		return time.Time{}, nil
	}
	t.Cleanup(func() { readMarkOfSync = readSyncMark })

	b, err := ParseBatch(batchOf(syncOf(inst, asOf, Wanted{DocExternalID: "doc", Name: "Plan.docs-note", Role: "owner"})))
	require.NoError(t, err)
	require.NoError(t, b.Items[0].check(b))
	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	run := &batchRun{apps: map[string]string{}}
	require.NoError(t, run.applySync(inst, r, b, &b.Items[0], "docsng"))

	require.Equal(t, 2, reads, "the removal saw the newer mark")
	stored, err := inst.VFS().FileByID(half.ID())
	require.NoError(t, err)
	_, err = inst.VFS().OpenFile(stored)
	require.Error(t, err, "no storage is written after the stop")
}

// #5749 R7/R9: a pointer trashed, and its folder made a drive, between the
// inventory of the sync and the read again of the pointer is not restored
// into that drive.
func TestASyncRestoresFromTheStateReadAgain(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	plans, err := vfs.Mkdir(fs, "/Plans", nil)
	require.NoError(t, err)
	file := pointerFile(t, inst, plans.ID(), "Plan.docs-note", "doc")
	asOf := time.Now().UTC()
	openFile = func(fs vfs.VFS, f *vfs.FileDoc) (vfs.File, error) {
		openFile = openStorage
		opened, err := openStorage(fs, f)
		require.NoError(t, err)
		stored, err := fs.FileByID(f.ID())
		require.NoError(t, err)
		_, err = vfs.TrashFile(fs, stored)
		require.NoError(t, err)
		require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true, Description: "Plans",
			Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{plans.ID()}}}}))
		return opened, nil
	}
	t.Cleanup(func() { openFile = openStorage })

	trashed := false
	b, err := ParseBatch(batchOf(syncOf(inst, asOf, Wanted{DocExternalID: "doc", Name: "Plan.docs-note", Role: "owner", Trashed: &trashed})))
	require.NoError(t, err)
	require.NoError(t, b.Items[0].check(b))
	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	run := &batchRun{apps: map[string]string{}}
	require.NoError(t, run.applySync(inst, r, b, &b.Items[0], "docsng"))

	stored, err := fs.FileByID(file.ID())
	require.NoError(t, err)
	require.False(t, !stored.Trashed && stored.DirID == plans.ID(), "not restored into the drive")
}

// syncAfterARead runs a sync that wants the pointer out of the trash, and
// calls between, once, after the inventory and before the pointer is read
// again.
func syncAfterARead(t *testing.T, inst *instance.Instance, between func(f *vfs.FileDoc)) {
	t.Helper()
	asOf := time.Now().UTC()
	openFile = func(fs vfs.VFS, f *vfs.FileDoc) (vfs.File, error) {
		openFile = openStorage
		opened, err := openStorage(fs, f)
		require.NoError(t, err)
		between(f)
		return opened, nil
	}
	t.Cleanup(func() { openFile = openStorage })
	trashed := false
	b, err := ParseBatch(batchOf(syncOf(inst, asOf, Wanted{DocExternalID: "doc", Name: "Plan.docs-note", Role: "owner", Trashed: &trashed})))
	require.NoError(t, err)
	require.NoError(t, b.Items[0].check(b))
	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	run := &batchRun{apps: map[string]string{}}
	require.NoError(t, run.applySync(inst, r, b, &b.Items[0], "docsng"))
}

// A pointer a person trashed after the read of the sync stays in the trash,
// and no folder of the app is made for it.
func TestASyncLeavesAPointerTrashedByAPersonSinceTheRead(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	plans, err := vfs.Mkdir(fs, "/Plans", nil)
	require.NoError(t, err)
	file := pointerFile(t, inst, plans.ID(), "Plan.docs-note", "doc")
	syncAfterARead(t, inst, func(f *vfs.FileDoc) {
		stored, err := fs.FileByID(f.ID())
		require.NoError(t, err)
		stored.CozyMetadata.UpdatedAt = time.Now().Add(time.Second)
		_, err = vfs.TrashFile(fs, stored)
		require.NoError(t, err)
		require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true, Description: "Plans",
			Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{plans.ID()}}}}))
	})
	stored, err := fs.FileByID(file.ID())
	require.NoError(t, err)
	require.True(t, stored.Trashed)
	_, err = fs.DirByPath("/Docs")
	require.Error(t, err, "no folder of the app")
}

// The folder of the pointer trashed, and made a drive, between the inventory
// and the read again: the pointer does not come back into that drive.
func TestASyncDoesNotRestoreAPointerWhoseFolderWasTrashedSinceTheRead(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	plans, err := vfs.Mkdir(fs, "/Plans", nil)
	require.NoError(t, err)
	file := pointerFile(t, inst, plans.ID(), "Plan.docs-note", "doc")
	syncAfterARead(t, inst, func(*vfs.FileDoc) {
		dir, err := fs.DirByID(plans.ID())
		require.NoError(t, err)
		_, err = vfs.TrashDir(fs, dir)
		require.NoError(t, err)
		require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true, Description: "Plans",
			Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{plans.ID()}}}}))
	})
	stored, err := fs.FileByID(file.ID())
	require.NoError(t, err)
	dir, err := fs.DirByID(plans.ID())
	require.NoError(t, err)
	require.False(t, stored.DirID == plans.ID() && dir.RestorePath == "", "not back in the drive")
}

// #5749 R3: a sync that finds a newer mark when it finishes leaves the
// tombstones to the newer sync.
func TestASyncThatFindsANewerMarkKeepsTheTombstones(t *testing.T) {
	inst := pointerInstance(t)
	t0 := time.Now().Add(-time.Hour).UTC()
	_, err := writeAsOf(inst, syncMarkID(docsMime), t0.Add(3*time.Minute))
	require.NoError(t, err)
	require.NoError(t, writeTombstone(inst, docsMime, "doc", t0.Add(time.Minute)))

	require.NoError(t, writeSyncMark(inst, docsMime, t0.Add(2*time.Minute)))
	removed, err := removedAfter(inst, docsMime, "doc", t0)
	require.NoError(t, err)
	require.True(t, removed, "the tombstone stays")
}
