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

// A rename and a tag of a pointer in the trash, as the files API does them
// (read through DirOrFileByID), keep the trace of its place: a restore from
// Docs still reaches it.
func TestTheTrashTraceSurvivesAChangeInTheTrash(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	t0 := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", t0))))
	_, err := vfs.TrashFile(fs, livePointer(t, inst, "doc"))
	require.NoError(t, err)
	trashed := trashedPointers(t, inst, "doc")
	require.Len(t, trashed, 1)

	_, file, err := fs.DirOrFileByID(trashed[0].ID())
	require.NoError(t, err)
	name, tags := "Renamed.docs-note", []string{"kept"}
	file, err = vfs.ModifyFileMetadata(fs, file, &vfs.DocPatch{Name: &name, Tags: &tags})
	require.NoError(t, err)
	require.Equal(t, vfs.TrashedFromPersonal, file.TrashedFrom)

	require.NoError(t, deliver(batchOf(commandOf(inst, OpRestore, "doc", time.Now().UTC(), ""))))
	require.Len(t, pointersOf(t, inst, "doc"), 1, "the restore from Docs reaches it")
}

// A write that comes with another trace keeps the one the stack wrote.
func TestTheTrashTraceIsWrittenByTheStackOnly(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	_, root := ownedDrive(t, inst)
	file := pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc")
	trashed, err := vfs.TrashFile(fs, file)
	require.NoError(t, err)
	stored, err := fs.FileByID(trashed.ID())
	require.NoError(t, err)
	require.Contains(t, stored.TrashedFrom, vfs.TrashedFromDrive)

	forged := stored.Clone().(*vfs.FileDoc)
	forged.TrashedFrom = vfs.TrashedFromPersonal
	require.NoError(t, fs.UpdateFileDoc(stored, forged))
	again, err := fs.FileByID(trashed.ID())
	require.NoError(t, err)
	require.Equal(t, stored.TrashedFrom, again.TrashedFrom)

	require.NoError(t, deliver(batchOf(commandOf(inst, OpRemove, "doc", time.Now().Add(time.Second).UTC(), ""))))
	_, err = fs.FileByID(trashed.ID())
	require.NoError(t, err, "a personal remove does not take a pointer of the drive")
}

// A drive restore puts a pointer back only in a drive it was trashed from: a
// new drive on the path of the old one does not get it.
func TestADriveRestoreDoesNotPutThePointerInAnotherDrive(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	_, root := ownedDrive(t, inst)
	file := pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc")
	trashedAt := time.Now().UTC()
	require.NoError(t, deliver(batchOf(commandOf(inst, OpTrash, "doc", trashedAt, `,"scope":"drive"`))))
	old := "Old"
	_, err := vfs.ModifyDirMetadata(fs, root, &vfs.DocPatch{Name: &old})
	require.NoError(t, err)
	again, err := vfs.Mkdir(fs, "/Team", nil)
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true, Description: "B",
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{again.ID()}}}}))

	require.NoError(t, deliver(batchOf(commandOf(inst, OpRestore, "doc", trashedAt.Add(time.Second), `,"scope":"drive"`))))
	stored, err := fs.FileByID(file.ID())
	require.NoError(t, err)
	require.True(t, stored.Trashed, "it stays in the trash rather than show in drive B")
}

// The trace of a new file is never the one sent.
func TestANewFileHasNoTrashTrace(t *testing.T) {
	inst := pointerInstance(t)
	doc, err := vfs.NewFileDoc("forged.txt", consts.RootDirID, 0, nil, "text/plain", "text", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	doc.TrashedFrom = vfs.TrashedFromPersonal
	f, err := inst.VFS().CreateFile(doc, nil)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	stored, err := inst.VFS().FileByID(doc.ID())
	require.NoError(t, err)
	require.Empty(t, stored.TrashedFrom)
}
