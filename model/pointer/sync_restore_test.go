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

// A sync that wants a trashed pointer out of the trash restores it as a
// restore does: never into the drive its folder became.
func TestSyncRestoreOfAPointerWhoseFolderIsADriveNow(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", time.Now().Add(-time.Hour).UTC()))))
	sub, err := vfs.MkdirAll(fs, "/Projects/Sub")
	require.NoError(t, err)
	pointer := livePointer(t, inst, "doc")
	_, err = vfs.ModifyFileMetadata(fs, pointer, &vfs.DocPatch{DirID: &sub.DocID})
	require.NoError(t, err)
	sub, err = fs.DirByID(sub.ID())
	require.NoError(t, err)
	_, err = vfs.TrashDir(fs, sub)
	require.NoError(t, err)
	again, err := vfs.Mkdir(fs, "/Projects/Sub", nil)
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{again.ID()}}}}))

	out := false
	require.NoError(t, deliver(batchOf(syncOf(inst, time.Now().UTC(), Wanted{DocExternalID: "doc", Name: "Plan.docs-note", Role: "editor", Trashed: &out}))))
	restored, err := fs.FileByID(pointer.ID())
	require.NoError(t, err)
	require.False(t, restored.Trashed)
	path, err := restored.Path(fs)
	require.NoError(t, err)
	require.Equal(t, "/Docs/Plan.docs-note", path)
}
