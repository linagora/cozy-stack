package pointer

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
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
		require.NoError(t, RecordMovedOutOfPersonalFolder(inst, f))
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
	require.NoError(t, RecordMovedOutOfPersonalFolder(inst, left))
	require.NoError(t, fs.DestroyDirAndContent(gone, fs.EnsureErased))
	there := pointerFile(t, inst, appFolder.ID(), "Third.docs-note", "third")
	require.NoError(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "third", "Third.docs-note", gone.ID(), t0))))
	require.Equal(t, there.ID(), livePointer(t, inst, "third").ID())
}
