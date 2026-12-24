package pointer

import (
	"testing"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/stretchr/testify/require"
)

// A folder bound before the stack gave it the reference of the app gets it,
// and stays the folder of the pointers.
func TestTheBoundFolderGetsTheReferenceOfTheApp(t *testing.T) {
	inst := pointerInstance(t)
	dir, err := EnsureFolder(inst, "docsng")
	require.NoError(t, err)
	require.Contains(t, dir.ReferencedBy, appReference("docsng"))
	without := dir.Clone().(*vfs.DirDoc)
	without.ReferencedBy = []couchdb.DocReference{}
	require.NoError(t, inst.VFS().UpdateDirDoc(dir, without))

	again, err := EnsureFolder(inst, "docsng")
	require.NoError(t, err)
	require.Equal(t, dir.ID(), again.ID())
	require.Contains(t, again.ReferencedBy, appReference("docsng"))
}
