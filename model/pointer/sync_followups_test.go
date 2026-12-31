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
	rereadSyncMark = func(inst *instance.Instance, mime string) (time.Time, error) {
		reads++
		if reads > 1 {
			return asOf.Add(time.Minute), nil
		}
		return time.Time{}, nil
	}
	t.Cleanup(func() { rereadSyncMark = readSyncMark })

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

// syncAfterARead runs a sync that wants the pointer out of the trash, and
// calls between, once, after the inventory and before the pointer is read
// again (nil: nothing between).
func syncAfterARead(t *testing.T, inst *instance.Instance, asOf time.Time, between func(f *vfs.FileDoc)) {
	t.Helper()
	syncWantingAfterARead(t, inst, asOf, false, between)
}

func afterNextPointerOpen(t *testing.T, between func(*vfs.FileDoc)) {
	t.Helper()
	openFile = func(fs vfs.VFS, f *vfs.FileDoc) (vfs.File, error) {
		openFile = openStorage
		opened, err := openStorage(fs, f)
		require.NoError(t, err)
		between(f)
		return opened, nil
	}
	t.Cleanup(func() { openFile = openStorage })
}

// syncWantingAfterARead is syncAfterARead, the pointer wanted in or out of
// the trash.
func syncWantingAfterARead(t *testing.T, inst *instance.Instance, asOf time.Time, trashed bool, between func(f *vfs.FileDoc)) {
	t.Helper()
	if between != nil {
		afterNextPointerOpen(t, between)
	}
	b, err := ParseBatch(batchOf(syncOf(inst, asOf, Wanted{DocExternalID: "doc", Name: "Plan.docs-note", Role: "owner", Trashed: &trashed})))
	require.NoError(t, err)
	require.NoError(t, b.Items[0].check(b))
	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	run := &batchRun{apps: map[string]string{}}
	require.NoError(t, run.applySync(inst, r, b, &b.Items[0], "docsng"))
}

func makeDrive(t *testing.T, inst *instance.Instance, dir *vfs.DirDoc) {
	t.Helper()
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true, Description: dir.DocName,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{dir.ID()}}}}))
}

func requireRestoredInTheAppFolder(t *testing.T, inst *instance.Instance, id string) {
	t.Helper()
	stored, err := inst.VFS().FileByID(id)
	require.NoError(t, err)
	require.False(t, stored.Trashed, "restored")
	path, err := stored.Path(inst.VFS())
	require.NoError(t, err)
	require.Equal(t, "/Docs/Plan.docs-note", path, "in the folder of the app, not in the drive")
}

// The folder of a pointer made a drive between the inventory and the read
// again: the pointer is the drive's now, and the sync leaves it.
func TestASyncLeavesAPointerWhoseFolderBecameADrive(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	plans, err := vfs.Mkdir(fs, "/Plans", nil)
	require.NoError(t, err)
	file := pointerFile(t, inst, plans.ID(), "Plan.docs-note", "doc")
	syncWantingAfterARead(t, inst, time.Now().UTC(), true, func(*vfs.FileDoc) {
		makeDrive(t, inst, plans)
	})
	stored, err := fs.FileByID(file.ID())
	require.NoError(t, err)
	require.False(t, stored.Trashed, "the sync does not trash a pointer of the drive")
}

// A pointer whose identity a remove took between the inventory and the read
// again (a file with a content keeps it) is left alone, without a panic.
func TestASyncLeavesAPointerWhoseIdentityWasTaken(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	file := pointerFile(t, inst, consts.RootDirID, "Plan.docs-note", "doc")
	syncWantingAfterARead(t, inst, time.Now().UTC(), true, func(f *vfs.FileDoc) {
		stored, err := fs.FileByID(f.ID())
		require.NoError(t, err)
		stored.SetNewPointer(vfs.Pointer{})
		_, err = vfs.ModifyFileMetadata(fs, stored, &vfs.DocPatch{})
		require.NoError(t, err)
	})
	stored, err := fs.FileByID(file.ID())
	require.NoError(t, err)
	require.Nil(t, stored.Pointer)
	require.False(t, stored.Trashed)
}

// #5749 R7/R9: a pointer trashed, and its folder made a drive, between the
// inventory of the sync and the read again of the pointer is restored in the
// folder of the app, not in that drive.
func TestASyncRestoresFromTheStateReadAgain(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	plans, err := vfs.Mkdir(fs, "/Plans", nil)
	require.NoError(t, err)
	file := pointerFile(t, inst, plans.ID(), "Plan.docs-note", "doc")
	syncAfterARead(t, inst, time.Now().UTC(), func(f *vfs.FileDoc) {
		stored, err := fs.FileByID(f.ID())
		require.NoError(t, err)
		_, err = vfs.TrashFile(fs, stored)
		require.NoError(t, err)
		makeDrive(t, inst, plans)
	})
	requireRestoredInTheAppFolder(t, inst, file.ID())
}

// #5749 R7/R9: the folder of the pointer trashed between the inventory and
// the read again, and a drive made on its path: the pointer stays in the
// trash with its folder, out of that drive.
func TestASyncLeavesAPointerWhoseFolderWasTrashedSinceTheRead(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	_, err := vfs.Mkdir(fs, "/Projects", nil)
	require.NoError(t, err)
	plans, err := vfs.Mkdir(fs, "/Projects/Plans", nil)
	require.NoError(t, err)
	file := pointerFile(t, inst, plans.ID(), "Plan.docs-note", "doc")
	syncAfterARead(t, inst, time.Now().UTC(), func(*vfs.FileDoc) {
		dir, err := fs.DirByID(plans.ID())
		require.NoError(t, err)
		_, err = vfs.TrashDir(fs, dir)
		require.NoError(t, err)
		again, err := vfs.Mkdir(fs, "/Projects/Plans", nil)
		require.NoError(t, err)
		makeDrive(t, inst, again)
	})
	stored, err := fs.FileByID(file.ID())
	require.NoError(t, err)
	require.True(t, stored.Trashed, "kept with its folder")
	require.Equal(t, plans.ID(), stored.DirID)
}

// A pointer a person changed after the read of the service, already in the
// trash at the inventory, stays there, and no folder of the app is made for
// it.
func TestASyncLeavesAPointerAPersonChangedSinceTheRead(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	_, err := vfs.Mkdir(fs, "/Projects", nil)
	require.NoError(t, err)
	plans, err := vfs.Mkdir(fs, "/Projects/Plans", nil)
	require.NoError(t, err)
	file := pointerFile(t, inst, plans.ID(), "Plan.docs-note", "doc")
	asOf := time.Now().UTC()
	stored, err := fs.FileByID(file.ID())
	require.NoError(t, err)
	stored.CozyMetadata.UpdatedAt = asOf.Add(time.Second)
	require.NoError(t, couchdb.UpdateDoc(inst, stored))
	dir, err := fs.DirByID(plans.ID())
	require.NoError(t, err)
	_, err = vfs.TrashDir(fs, dir)
	require.NoError(t, err)
	again, err := vfs.Mkdir(fs, "/Projects/Plans", nil)
	require.NoError(t, err)
	makeDrive(t, inst, again)

	syncAfterARead(t, inst, asOf, nil)
	stored, err = fs.FileByID(file.ID())
	require.NoError(t, err)
	require.True(t, stored.Trashed, "left in the trash")
	_, err = fs.DirByPath("/Docs")
	require.Error(t, err, "no folder of the app")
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

// A pointer trashed under a suffixed name, as the trash already held its
// name, comes back with its own name on a restore.
func TestARestoreKeepsTheNameOfThePointer(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	t0 := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", t0))))
	id := livePointer(t, inst, "doc").ID()
	other := pointerFile(t, inst, consts.RootDirID, "Plan.docs-note", "other")
	_, err := vfs.TrashFile(fs, other)
	require.NoError(t, err)

	require.NoError(t, deliver(batchOf(commandOf(inst, OpTrash, "doc", t0.Add(time.Minute), ""))))
	trashed, err := fs.FileByID(id)
	require.NoError(t, err)
	require.True(t, trashed.Trashed)
	require.NotEqual(t, "Plan.docs-note", trashed.DocName, "suffixed in the trash")
	require.NoError(t, deliver(batchOf(commandOf(inst, OpRestore, "doc", t0.Add(2*time.Minute), ""))))
	restored, err := fs.FileByID(id)
	require.NoError(t, err)
	require.False(t, restored.Trashed)
	require.Equal(t, "Plan.docs-note", restored.DocName)
}

// The same for a pointer of a drive, by the drive commands.
func TestADriveRestoreKeepsTheNameOfThePointer(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	_, root := ownedDrive(t, inst)
	id := pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc").ID()
	// After the pointer, which a person makes now.
	t0 := time.Now().Add(time.Second).UTC()
	other := pointerFile(t, inst, consts.RootDirID, "Plan.docs-note", "other")
	_, err := vfs.TrashFile(fs, other)
	require.NoError(t, err)

	require.NoError(t, deliver(batchOf(commandOf(inst, OpTrash, "doc", t0, `,"scope":"drive"`))))
	trashed, err := fs.FileByID(id)
	require.NoError(t, err)
	require.True(t, trashed.Trashed)
	require.NotEqual(t, "Plan.docs-note", trashed.DocName, "suffixed in the trash")
	require.NoError(t, deliver(batchOf(commandOf(inst, OpRestore, "doc", t0.Add(time.Minute), `,"scope":"drive"`))))
	restored, err := fs.FileByID(id)
	require.NoError(t, err)
	require.False(t, restored.Trashed)
	require.Equal(t, root.ID(), restored.DirID)
	require.Equal(t, "Plan.docs-note", restored.DocName)
}

// A pointer restored when another file took its name in its folder gets the
// name the stack gives a taken one, "Plan (2).docs-note", by a restore, an
// ensure out of the trash, a sync and a drive restore.
func TestARestoreIntoATakenNameGetsTheStackSuffix(t *testing.T) {
	for _, how := range []string{"restore", "ensure", "sync", "drive restore"} {
		t.Run(how, func(t *testing.T) {
			inst := pointerInstance(t)
			fs := inst.VFS()
			// After the pointer of the drive, which a person makes now.
			t0 := time.Now().Add(time.Second).UTC()
			scope, dirID := "", ""
			var id string
			if how == "drive restore" {
				_, root := ownedDrive(t, inst)
				dirID = root.ID()
				id = pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc").ID()
				scope = `,"scope":"drive"`
			} else {
				require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", t0))))
				pointer := livePointer(t, inst, "doc")
				id, dirID = pointer.ID(), pointer.DirID
			}
			require.NoError(t, deliver(batchOf(commandOf(inst, OpTrash, "doc", t0.Add(time.Minute), scope))))
			taker := pointerFile(t, inst, dirID, "Plan.docs-note", "other")
			require.Equal(t, "Plan.docs-note", taker.DocName)

			at := t0.Add(2 * time.Minute)
			switch how {
			case "restore", "drive restore":
				require.NoError(t, deliver(batchOf(commandOf(inst, OpRestore, "doc", at, scope))))
			case "ensure":
				require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", at))))
			case "sync":
				out := false
				require.NoError(t, deliver(batchOf(syncOf(inst, at, Wanted{DocExternalID: "doc", Name: "Plan.docs-note", Role: "editor", Trashed: &out}))))
			}
			restored, err := fs.FileByID(id)
			require.NoError(t, err)
			require.False(t, restored.Trashed)
			require.Equal(t, "Plan (2).docs-note", restored.DocName)
		})
	}
}
