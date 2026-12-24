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

// A personal pointer the person moves into a drive she owns stands for her
// personal pointer: the commands and the sync create nothing next to it and
// leave it to the drive, until she takes it out or deletes it.
func TestPointerMovedIntoAnOwnedDrive(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	t0 := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", t0))))
	personal := livePointer(t, inst, "doc")
	home := personal.DirID
	team, err := vfs.Mkdir(fs, "/Team", nil)
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{team.ID()}}}}))
	moved, err := vfs.ModifyFileMetadata(fs, personal, &vfs.DocPatch{DirID: &team.DocID})
	require.NoError(t, err)
	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	inDrive := func() []*vfs.FileDoc {
		t.Helper()
		files, err := r.FindTrustedByExternalID(docsMime, "doc", ScopeDrive)
		require.NoError(t, err)
		return files
	}
	personalOnly := func() []*vfs.FileDoc {
		t.Helper()
		files, err := r.FindTrustedByExternalID(docsMime, "doc", ScopePersonal)
		require.NoError(t, err)
		return files
	}

	// A restore in Docs, an access change, the nightly sync: nothing in Docs.
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", t0.Add(time.Minute)))))
	require.NoError(t, deliver(batchOf(syncOf(inst, t0.Add(2*time.Minute), Wanted{DocExternalID: "doc", Name: "Plan.docs-note", Role: "editor"}))))
	require.Empty(t, personalOnly())
	require.Len(t, inDrive(), 1)

	// A personal remove leaves it: it belongs to the drive.
	require.NoError(t, deliver(batchOf(commandOf(inst, OpRemove, "doc", t0.Add(3*time.Minute), ""))))
	require.Len(t, inDrive(), 1)

	// Taken out of the drive, it is personal again.
	moved, err = fs.FileByID(moved.ID())
	require.NoError(t, err)
	_, err = vfs.ModifyFileMetadata(fs, moved, &vfs.DocPatch{DirID: &home})
	require.NoError(t, err)
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Renamed.docs-note", t0.Add(4*time.Minute)))))
	require.Len(t, personalOnly(), 1)
	require.Equal(t, moved.ID(), personalOnly()[0].ID())
	require.Equal(t, "Renamed.docs-note", personalOnly()[0].DocName)

	// Put back in the drive then deleted by the person: the next ensure makes a personal one.
	back, err := fs.FileByID(moved.ID())
	require.NoError(t, err)
	back, err = vfs.ModifyFileMetadata(fs, back, &vfs.DocPatch{DirID: &team.DocID})
	require.NoError(t, err)
	require.NoError(t, fs.DestroyFile(back))
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", t0.Add(5*time.Minute)))))
	require.Len(t, personalOnly(), 1)
	require.Empty(t, inDrive())
}
