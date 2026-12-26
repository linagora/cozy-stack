package pointer

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/stretchr/testify/require"
)

// A pointer trashed alone is restored in the folder it was trashed from. When
// a shared drive took that place since, the pointer goes to the folder of the
// app: the members of the drive would see its title.
func TestRestoreOfAPointerWhoseFolderIsADriveNow(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", time.Now().Add(-time.Hour).UTC()))))
	sub, err := vfs.MkdirAll(fs, "/Projects/Sub")
	require.NoError(t, err)
	pointer := livePointer(t, inst, "doc")
	moved, err := vfs.ModifyFileMetadata(fs, pointer, &vfs.DocPatch{DirID: &sub.DocID})
	require.NoError(t, err)
	_, err = vfs.TrashFile(fs, moved)
	require.NoError(t, err)
	sub, err = fs.DirByID(sub.ID())
	require.NoError(t, err)
	_, err = vfs.TrashDir(fs, sub)
	require.NoError(t, err)
	again, err := vfs.Mkdir(fs, "/Projects/Sub", nil)
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{again.ID()}}}}))

	require.NoError(t, deliver(batchOf(commandOf(inst, OpRestore, "doc", time.Now().UTC(), ""))))
	restored, err := fs.FileByID(pointer.ID())
	require.NoError(t, err)
	require.False(t, restored.Trashed)
	path, err := restored.Path(fs)
	require.NoError(t, err)
	require.Equal(t, "/Docs/Plan.docs-note", path)
}

// The same through the ensure of a reconcile, with trashed: false.
func TestEnsureRestoreOfAPointerWhoseFolderIsADriveNow(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", time.Now().Add(-time.Hour).UTC()))))
	sub, err := vfs.MkdirAll(fs, "/Projects/Sub")
	require.NoError(t, err)
	pointer := livePointer(t, inst, "doc")
	moved, err := vfs.ModifyFileMetadata(fs, pointer, &vfs.DocPatch{DirID: &sub.DocID})
	require.NoError(t, err)
	_, err = vfs.TrashFile(fs, moved)
	require.NoError(t, err)
	sub, err = fs.DirByID(sub.ID())
	require.NoError(t, err)
	_, err = vfs.TrashDir(fs, sub)
	require.NoError(t, err)
	again, err := vfs.Mkdir(fs, "/Projects/Sub", nil)
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{again.ID()}}}}))

	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", time.Now().UTC()))))
	restored, err := fs.FileByID(pointer.ID())
	require.NoError(t, err)
	require.False(t, restored.Trashed)
	path, err := restored.Path(fs)
	require.NoError(t, err)
	require.Equal(t, "/Docs/Plan.docs-note", path)
}

// A restore older than a gesture of the person changes nothing, and makes no
// folder of the app.
func TestAStaleRestoreMakesNoFolder(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	sub, err := vfs.MkdirAll(fs, "/Projects/Sub")
	require.NoError(t, err)
	// Written by the person now, after the read of the service.
	pointer, err := vfs.NewFileDoc("Plan.docs-note", sub.ID(), 0, nil, docsMime, "", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	pointer.SetNewPointer(vfs.Pointer{ExternalID: "doc", Role: "editor"})
	pointer.CozyMetadata = vfs.NewCozyMetadata(inst.PageURL("/", nil))
	f, err := fs.CreateFile(pointer, nil)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	_, err = vfs.TrashFile(fs, pointer)
	require.NoError(t, err)
	sub, err = fs.DirByID(sub.ID())
	require.NoError(t, err)
	_, err = vfs.TrashDir(fs, sub)
	require.NoError(t, err)
	again, err := vfs.Mkdir(fs, "/Projects/Sub", nil)
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{again.ID()}}}}))

	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", time.Now().Add(-time.Hour).UTC()))))
	_, err = fs.DirByPath("/Docs")
	require.Error(t, err, "no folder of the app for a restore refused")
	stored, err := fs.FileByID(pointer.ID())
	require.NoError(t, err)
	require.True(t, stored.Trashed)
}

// The same for the restore of one file: renamed in the trash after the date
// of the restore, the pointer keeps the folder it is to come back to.
func TestAStaleRestoreOfOneFileKeepsItsRestorePath(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	plans, err := vfs.Mkdir(fs, "/Plans", nil)
	require.NoError(t, err)
	pointer := pointerFile(t, inst, plans.ID(), "Plan.docs-note", "doc")
	trashed, err := vfs.TrashFile(fs, pointer)
	require.NoError(t, err)
	trashedAt := time.Now().Add(-time.Hour).UTC()
	trashed.CozyMetadata.TrashedAt = &trashedAt
	trashed.Pointer.AsOf = trashedAt
	require.NoError(t, couchdb.UpdateDoc(inst, trashed))
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{plans.ID()}}}}))
	renamed := "Renamed.docs-note"
	_, err = vfs.ModifyFileMetadata(fs, storedFile(t, inst, pointer.ID()), &vfs.DocPatch{Name: &renamed})
	require.NoError(t, err)

	require.NoError(t, deliver(batchOf(fileGestureOf(inst, OpRestore, "doc", pointer.ID(), time.Now().Add(-time.Minute).UTC()))))
	stored := storedFile(t, inst, pointer.ID())
	require.True(t, stored.Trashed)
	require.Equal(t, "/Plans", stored.RestorePath)
	_, err = fs.DirByPath("/Docs")
	require.Error(t, err, "no folder of the app for a restore refused")
}
