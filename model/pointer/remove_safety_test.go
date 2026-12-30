package pointer

import (
	"io"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/stretchr/testify/require"
)

// writeContent gives the file a new content, as an upload of the files API.
func writeContent(t *testing.T, inst *instance.Instance, file *vfs.FileDoc, content string) *vfs.FileDoc {
	t.Helper()
	updated := file.Clone().(*vfs.FileDoc)
	updated.ByteSize = int64(len(content))
	updated.MD5Sum = nil
	updated.UpdatedAt = time.Now()
	f, err := inst.VFS().CreateFile(updated, file)
	require.NoError(t, err)
	_, err = f.Write([]byte(content))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	stored, err := inst.VFS().FileByID(file.ID())
	require.NoError(t, err)
	return stored
}

func readContent(t *testing.T, inst *instance.Instance, id string) string {
	t.Helper()
	file, err := inst.VFS().FileByID(id)
	require.NoError(t, err)
	f, err := inst.VFS().OpenFile(file)
	require.NoError(t, err)
	content, err := io.ReadAll(f)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	return string(content)
}

// An upload that ends after the remove read the pointer keeps its bytes.
func TestRemoveKeepsAContentWrittenMeanwhile(t *testing.T) {
	inst := pointerInstance(t)
	require.NoError(t, deliver(batchOf(ensureOf(inst, "doc", "Plan.docs-note", "owner"))))
	stale := livePointer(t, inst, "doc")
	writeContent(t, inst, stale, "Hello")

	_ = removePointer(inst, stale)
	require.Equal(t, "Hello", readContent(t, inst, stale.ID()))
}

// An empty pointer with an older content keeps that version: it only loses
// its identity.
func TestRemoveKeepsTheVersionsOfAnEmptyPointer(t *testing.T) {
	inst := pointerInstance(t)
	require.NoError(t, deliver(batchOf(ensureOf(inst, "doc", "Plan.docs-note", "owner"))))
	file := writeContent(t, inst, livePointer(t, inst, "doc"), "Draft")
	file = writeContent(t, inst, file, "")

	require.NoError(t, deliver(batchOf(commandOf(inst, OpRemove, "doc", time.Now().UTC(), ""))))
	kept, err := inst.VFS().FileByID(file.ID())
	require.NoError(t, err, "the file stays")
	require.Nil(t, kept.Pointer, "without its identity")
	versions, err := vfs.VersionsFor(inst, file.ID())
	require.NoError(t, err)
	require.NotEmpty(t, versions)
}
