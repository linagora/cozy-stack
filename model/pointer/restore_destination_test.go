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

// A pointer trashed with its folder is restored where the folder was. When a
// shared drive took that place since, the pointer goes to the folder of the
// app: the members of the drive would see its title.
func TestRestoreOfAPointerWhoseFolderIsADriveNow(t *testing.T) {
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

	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", time.Now().UTC()))))
	restored, err := fs.FileByID(pointer.ID())
	require.NoError(t, err)
	require.False(t, restored.Trashed)
	path, err := restored.Path(fs)
	require.NoError(t, err)
	require.Equal(t, "/Docs/Plan.docs-note", path)
}
