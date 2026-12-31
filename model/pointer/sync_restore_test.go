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
	moved, err := vfs.ModifyFileMetadata(fs, pointer, &vfs.DocPatch{DirID: &sub.DocID})
	require.NoError(t, err)
	_, err = vfs.TrashFile(fs, moved)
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

// A sync overtaken by a newer one (another worker, while this one lost its
// lock) removes and creates nothing more.
func TestAnOvertakenSyncStopsWriting(t *testing.T) {
	inst := pointerInstance(t)
	old := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", old))))
	require.NoError(t, writeSyncMark(inst, docsMime, time.Now().UTC()))
	b, err := ParseBatch(batchOf(syncOf(inst, old.Add(time.Minute), Wanted{DocExternalID: "new", Name: "New.docs-note", Role: "editor"})))
	require.NoError(t, err)
	require.NoError(t, b.Items[0].check(b))
	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	run := &batchRun{apps: map[string]string{}}
	require.NoError(t, run.applySync(inst, r, b, &b.Items[0], "docsng"))
	require.Len(t, pointersOf(t, inst, "doc"), 1, "not removed")
	require.Empty(t, pointersOf(t, inst, "new"), "not created")
}
