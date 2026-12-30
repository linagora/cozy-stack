package pointer

import (
	"fmt"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

// A personal folder moved into a drive of another instance, and refused by
// the app: the move destroys the folder, so the pointer comes back in the
// folder of the app in the personal space of its owner.
func TestAPointerMovedWithAPersonalFolderComesBackToTheAppFolder(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	folder, err := vfs.Mkdir(fs, "/Mine", nil)
	require.NoError(t, err)
	sub, err := vfs.Mkdir(fs, "/Mine/Sub", nil)
	require.NoError(t, err)
	for _, f := range []*vfs.FileDoc{
		pointerFile(t, inst, folder.ID(), "Plan.docs-note", "doc"),
		pointerFile(t, inst, sub.ID(), "Notes.docs-note", "other"),
	} {
		require.NoError(t, RecordMovedOutOfPersonalFolder(inst, f, movedTree(folder, sub)))
	}
	require.NoError(t, fs.DestroyDirAndContent(folder, fs.EnsureErased))
	appFolder, err := EnsureFolder(inst, "docsng")
	require.NoError(t, err)
	t0 := time.Now().Add(time.Second).UTC()
	backs := []string{
		moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", folder.ID(), t0),
		moveBackAcrossOf(inst.Domain, "other", "Notes.docs-note", sub.ID(), t0),
	}

	require.NoError(t, deliver(batchOf(backs...)))
	for _, doc := range []string{"doc", "other"} {
		require.Equal(t, appFolder.ID(), livePointer(t, inst, doc).DirID, doc)
	}

	// The batch again, or another answer to the same move: done.
	require.NoError(t, deliver(batchOf(backs...)))
	require.NoError(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", folder.ID(), t0.Add(time.Second)))))
	for _, doc := range []string{"doc", "other"} {
		require.Len(t, pointersOf(t, inst, doc), 1, doc)
	}

	// A pointer of the document already in the personal space is kept alone.
	gone, err := vfs.Mkdir(fs, "/Gone", nil)
	require.NoError(t, err)
	left := pointerFile(t, inst, gone.ID(), "Third.docs-note", "third")
	require.NoError(t, RecordMovedOutOfPersonalFolder(inst, left, movedTree(gone)))
	require.NoError(t, fs.DestroyDirAndContent(gone, fs.EnsureErased))
	there := pointerFile(t, inst, appFolder.ID(), "Third.docs-note", "third")
	require.NoError(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "third", "Third.docs-note", gone.ID(), t0))))
	require.Equal(t, there.ID(), livePointer(t, inst, "third").ID())
}

// The person moves the folder of the app itself to another instance. That
// folder is no longer the one of the app before a pointer leaves, so a
// refusal read while the move still runs brings the pointer back to a new
// folder of the app, out of the one the move destroys.
func TestAPointerMovedWithTheAppFolderComesBackToANewAppFolder(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	appFolder, err := EnsureFolder(inst, "docsng")
	require.NoError(t, err)
	sub, err := vfs.Mkdir(fs, appFolder.Fullpath+"/Sub", nil)
	require.NoError(t, err)
	member := testutils.NewSetup(t, t.Name()+"member").GetTestInstance()
	installPointerApp(t, member, "docsng", docsMime)
	t0 := time.Now().Add(time.Second).UTC()

	for _, dir := range []*vfs.DirDoc{appFolder, sub} {
		doc := "in-" + dir.DocName
		name := doc + ".docs-note"
		left := pointerFile(t, inst, dir.ID(), name, doc)
		require.NoError(t, RecordMovedOutOfPersonalFolder(inst, left, movedTree(appFolder, sub)))
		require.NoError(t, fs.DestroyFile(left))
		arrived := pointerFile(t, member, consts.RootDirID, name, doc)

		remove := fileGestureOf(member, OpRemove, doc, arrived.ID(), t0)
		require.NoError(t, deliver(batchOf(remove, moveBackAcrossOf(inst.Domain, doc, name, dir.ID(), t0))), doc)
		newFolder, err := EnsureFolder(inst, "docsng")
		require.NoError(t, err)
		require.NotEqual(t, appFolder.ID(), newFolder.ID())
		require.Equal(t, newFolder.ID(), livePointer(t, inst, doc).DirID, doc)
	}

	require.NoError(t, fs.DestroyDirAndContent(appFolder, fs.EnsureErased))
	for _, doc := range []string{"in-" + appFolder.DocName, "in-Sub"} {
		require.NotNil(t, livePointer(t, inst, doc), "kept once the move ends")
	}
}

// Without a folder of the app yet, the move back makes it.
func TestAPointerMovedWithAPersonalFolderMakesTheAppFolder(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	folder, err := vfs.Mkdir(fs, "/Mine", nil)
	require.NoError(t, err)
	left := pointerFile(t, inst, folder.ID(), "Plan.docs-note", "doc")
	require.NoError(t, RecordMovedOutOfPersonalFolder(inst, left, movedTree(folder)))
	require.NoError(t, fs.DestroyDirAndContent(folder, fs.EnsureErased))

	require.NoError(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", folder.ID(), time.Now().Add(time.Second).UTC()))))
	appFolder, err := EnsureFolder(inst, "docsng")
	require.NoError(t, err)
	require.Equal(t, appFolder.ID(), livePointer(t, inst, "doc").DirID)
}

// No folder of the app can be made: the move back is refused, and the remove
// of the arrival in the same batch waits, so the pointer stays where it
// arrived.
func TestAPointerMovedWithAPersonalFolderWithoutAnAppFolderStaysWhereItArrived(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	binding := &couchdb.JSONDoc{Type: consts.PointerFolders, M: map[string]interface{}{
		"_id": "docsng", "directory_id": consts.RootDirID,
	}}
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, binding))
	folder, err := vfs.Mkdir(fs, "/Mine", nil)
	require.NoError(t, err)
	left := pointerFile(t, inst, folder.ID(), "Plan.docs-note", "doc")
	require.NoError(t, RecordMovedOutOfPersonalFolder(inst, left, movedTree(folder)))
	require.NoError(t, fs.DestroyDirAndContent(folder, fs.EnsureErased))
	member := testutils.NewSetup(t, t.Name()+"member").GetTestInstance()
	installPointerApp(t, member, "docsng", docsMime)
	arrived := pointerFile(t, member, consts.RootDirID, "Plan.docs-note", "doc")
	t0 := time.Now().Add(time.Second).UTC()

	remove := fileGestureOf(member, OpRemove, "doc", arrived.ID(), t0)
	require.ErrorIs(t, deliver(batchOf(remove, moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", folder.ID(), t0))), rabbitmq.ErrMalformed)
	require.Empty(t, pointersOf(t, inst, "doc"))
	require.Equal(t, arrived.ID(), livePointer(t, member, "doc").ID())
}

// The person lost the document after the move: a move back read before her
// sync or the removal of the document writes nothing, and is done.
func TestAMoveBackReadBeforeALossWritesNothing(t *testing.T) {
	for name, lose := range map[string]func(inst *instance.Instance, at time.Time) error{
		"a removal": func(inst *instance.Instance, at time.Time) error { return writeTombstone(inst, docsMime, "doc", at) },
		"a sync":    func(inst *instance.Instance, at time.Time) error { return writeSyncMark(inst, docsMime, at) },
	} {
		t.Run(name, func(t *testing.T) {
			inst := pointerInstance(t)
			fs := inst.VFS()
			for _, personal := range []bool{true, false} {
				folder, err := vfs.Mkdir(fs, fmt.Sprintf("/Mine-%t", personal), nil)
				require.NoError(t, err)
				left := pointerFile(t, inst, folder.ID(), "Plan.docs-note", "doc")
				if personal {
					require.NoError(t, RecordMovedOutOfPersonalFolder(inst, left, movedTree(folder)))
					require.NoError(t, fs.DestroyDirAndContent(folder, fs.EnsureErased))
				} else {
					// A pointer moved alone, out of a personal folder.
					require.NoError(t, RecordMovedOut(inst, left))
					require.NoError(t, fs.DestroyFile(left))
				}
				t1 := time.Now().Add(time.Second).UTC()
				require.NoError(t, lose(inst, t1.Add(time.Second)))

				back := batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", folder.ID(), t1))
				require.NoError(t, deliver(back))
				require.Empty(t, pointersOf(t, inst, "doc"), personal)
				require.NoError(t, deliver(back))
				require.Empty(t, pointersOf(t, inst, "doc"), personal)
			}
		})
	}
}
