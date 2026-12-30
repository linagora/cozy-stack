package pointer

import (
	"testing"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/stretchr/testify/require"
)

// Afero moves the content before CouchDB takes the new name: a rename the
// database rejects leaves the content where the document still says it is.
func TestARejectedRenameKeepsTheContentReadable(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	require.NoError(t, deliver(batchOf(ensureOf(inst, "doc", "Plan.docs-note", "owner"))))
	stale := writeContent(t, inst, livePointer(t, inst, "doc"), "Hello")
	tags := []string{"changed"}
	_, err := vfs.ModifyFileMetadata(fs, stale.Clone().(*vfs.FileDoc), &vfs.DocPatch{Tags: &tags})
	require.NoError(t, err)

	name := "Budget.docs-note"
	_, err = vfs.ModifyFileMetadata(fs, stale, &vfs.DocPatch{Name: &name})
	require.Error(t, err, "the revision is stale")
	require.Equal(t, "Hello", readContent(t, inst, stale.ID()))
}
