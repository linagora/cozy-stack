package pointer

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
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
