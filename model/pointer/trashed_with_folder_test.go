package pointer

import (
	"os"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/stretchr/testify/require"
)

func TestPersonalEnsureLeavesAFolderTrashedBetweenReads(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	folder, err := vfs.Mkdir(fs, "/Plans", nil)
	require.NoError(t, err)
	file := pointerFile(t, inst, folder.ID(), "Plan.docs-note", "doc")
	b, err := ParseBatch(batchOf(ensureAt(inst, "doc", file.DocName, time.Now().UTC())))
	require.NoError(t, err)
	afterNextPointerOpen(t, func(*vfs.FileDoc) {
		_, err := vfs.TrashDir(fs, folder)
		require.NoError(t, err)
	})

	run := &batchRun{apps: map[string]string{}}
	require.NoError(t, run.applyPersonal(inst, b, &b.Items[0]))
	stored := storedFile(t, inst, file.ID())
	require.True(t, stored.Trashed)
	require.Equal(t, folder.ID(), stored.DirID)
	_, err = fs.DirByPath("/Plans")
	require.ErrorIs(t, err, os.ErrNotExist)
}

// A pointer trashed with its folder stays there whatever the app sends: a
// restore of it alone would make the folder again, beside the one in the
// trash. The restore of the folder takes it out.
func TestAPointerTrashedWithItsFolderStaysWithIt(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	_, root := ownedDrive(t, inst)
	for _, tc := range []struct {
		name, parent string
		send         func(doc, id string, asOf time.Time) string
	}{
		{"restore of the file", "", func(doc, id string, asOf time.Time) string {
			return fileGestureOf(inst, OpRestore, doc, id, asOf)
		}},
		{"personal restore", "", func(doc, _ string, asOf time.Time) string {
			return commandOf(inst, OpRestore, doc, asOf, "")
		}},
		{"personal ensure", "", func(doc, _ string, asOf time.Time) string {
			return ensureAt(inst, doc, "Plan.docs-note", asOf)
		}},
		{"sync", "", func(doc, _ string, asOf time.Time) string {
			restored := false
			return syncOf(inst, asOf, Wanted{DocExternalID: doc, Name: "Plan.docs-note", Trashed: &restored})
		}},
		{"drive restore", root.Fullpath, func(doc, _ string, asOf time.Time) string {
			return commandOf(inst, OpRestore, doc, asOf, `,"scope":"drive"`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := "doc-" + tc.name
			folder, err := vfs.Mkdir(fs, tc.parent+"/"+tc.name, nil)
			require.NoError(t, err)
			pointer := pointerFile(t, inst, folder.ID(), "Plan.docs-note", doc)
			trashedFolder, err := vfs.TrashDir(fs, folder)
			require.NoError(t, err)

			require.NoError(t, deliver(batchOf(tc.send(doc, pointer.ID(), time.Now().Add(time.Second).UTC()))))
			require.True(t, storedFile(t, inst, pointer.ID()).Trashed, "it stays with its folder")
			_, err = fs.DirByPath(folder.Fullpath)
			require.Error(t, err, "no folder made again")

			_, err = vfs.RestoreDir(fs, trashedFolder)
			require.NoError(t, err)
			require.False(t, storedFile(t, inst, pointer.ID()).Trashed)
		})
	}
}
