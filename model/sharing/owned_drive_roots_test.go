package sharing

import (
	"fmt"
	"os"
	"slices"
	"testing"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

func TestOwnedDriveRoots(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	missing, err := LoadOwnedDriveRoots(&instance.Instance{Domain: "missing-" + inst.Domain})
	require.True(t, couchdb.IsNoDatabaseError(err), "%v", err)
	require.Nil(t, missing)

	fs := inst.VFS()
	top := createTree(t, fs, H{"team/": H{"nested/": H{"sub/": H{}}}}, consts.RootDirID)
	nested, err := fs.DirByPath("/team/nested")
	require.NoError(t, err)
	sub, err := fs.DirByPath("/team/nested/sub")
	require.NoError(t, err)
	other := createTree(t, fs, H{"team2/": H{}}, consts.RootDirID)
	outer := createActiveDirSharing(t, inst, top.ID())
	outer.DriveRootType = "" // Legacy directory drive.
	require.NoError(t, couchdb.UpdateDoc(inst, outer))
	inner := createActiveDirSharing(t, inst, nested.ID())
	classic := createActiveDirSharing(t, inst, other.ID())
	classic.Drive = false
	require.NoError(t, couchdb.UpdateDoc(inst, classic))
	inactive := createActiveDirSharing(t, inst, other.ID())
	inactive.Active = false
	require.NoError(t, couchdb.UpdateDoc(inst, inactive))
	createActiveRecipientSharing(t, inst, other.ID(), false)

	roots, err := LoadOwnedDriveRoots(inst)
	require.NoError(t, err)
	both := []string{outer.ID(), inner.ID()}
	slices.Sort(both)
	for _, tc := range []struct {
		dir  *vfs.DirDoc
		want []string
	}{
		{top, []string{outer.ID()}},
		{nested, both},
		{sub, both},
		{other, nil},
	} {
		t.Run(tc.dir.Fullpath, func(t *testing.T) {
			ids, err := roots.DriveIDsContaining(tc.dir.ID())
			require.NoError(t, err)
			require.Equal(t, tc.want, ids)
		})
	}

	t.Run("DeepMovedTree", func(t *testing.T) {
		// Moving a tree under another directory can put its descendants
		// beyond the depth limit for creating a new directory.
		parent, path := top.ID(), top.Fullpath
		var dirs []interface{}
		for i := 1; i < vfs.MaxDepth; i++ {
			id := fmt.Sprintf("deep-%04d", i)
			path += "/d"
			dirs = append(dirs, &vfs.DirDoc{
				DocID: id, Type: consts.DirType, DocName: "d", DirID: parent, Fullpath: path,
			})
			parent = id
		}
		require.NoError(t, couchdb.BulkUpdateDocs(inst, consts.Files, dirs, make([]interface{}, len(dirs))))
		fresh, err := LoadOwnedDriveRoots(inst)
		require.NoError(t, err)
		ids, err := fresh.DriveIDsContaining(parent)
		require.NoError(t, err)
		require.Equal(t, []string{outer.ID()}, ids)
	})

	t.Run("FileAndFolderShareVerifiedAncestors", func(t *testing.T) {
		parent := createTree(t, fs, H{"shared/": H{"child/": H{}}}, nested.ID())
		child, err := fs.DirByPath("/team/nested/shared/child")
		require.NoError(t, err)
		parent.AddReferencedBy(classic.DocReference())
		require.NoError(t, couchdb.UpdateDoc(inst, parent))
		batch, err := LoadOwnedDriveRoots(inst)
		require.NoError(t, err)
		index := &recordingOwnedDriveIndexer{Indexer: batch.index}
		batch.index = index
		_, err = batch.DriveIDsContaining(parent.ID())
		require.NoError(t, err)
		index.reads = nil
		f := &vfs.FileDoc{DirID: child.ID()}
		ids, sharingIDs, err := batch.FileSharingIDs(f)
		require.NoError(t, err)
		require.Equal(t, both, ids)
		require.Contains(t, sharingIDs, classic.ID())
		require.Equal(t, []string{child.ID()}, index.reads)
		sharingIDs[slices.Index(sharingIDs, classic.ID())] = "changed by caller"

		index.reads = nil
		ids, sharingIDs, err = batch.FileSharingIDs(&vfs.FileDoc{DirID: child.ID()})
		require.NoError(t, err)
		require.Equal(t, both, ids)
		require.Contains(t, sharingIDs, classic.ID())
		require.Empty(t, index.reads)
	})

	t.Run("CacheAndMove", func(t *testing.T) {
		sibling := createTree(t, fs, H{"sibling/": H{}}, nested.ID())
		batch, err := LoadOwnedDriveRoots(inst)
		require.NoError(t, err)
		index := &recordingOwnedDriveIndexer{Indexer: batch.index}
		batch.index = index

		ids, err := batch.DriveIDsContaining(sub.ID())
		require.NoError(t, err)
		require.Equal(t, both, ids)
		require.Equal(t, []string{sub.ID(), nested.ID(), top.ID(), consts.RootDirID}, index.reads)
		ids[0] = "changed by caller"

		index.reads = nil
		ids, err = batch.DriveIDsContaining(sub.ID())
		require.NoError(t, err)
		require.Equal(t, both, ids)
		ids, err = batch.DriveIDsContaining(sibling.ID())
		require.NoError(t, err)
		require.Equal(t, both, ids)
		ids, err = batch.DriveIDsContaining(other.ID())
		require.NoError(t, err)
		require.Empty(t, ids)
		require.Equal(t, []string{sibling.ID(), other.ID()}, index.reads)

		destination := other.ID()
		moved, err := vfs.ModifyDirMetadata(fs, sibling, &vfs.DocPatch{DirID: &destination})
		require.NoError(t, err)
		require.Equal(t, sibling.ID(), moved.ID())
		fresh, err := LoadOwnedDriveRoots(inst)
		require.NoError(t, err)
		ids, err = fresh.DriveIDsContaining(moved.ID())
		require.NoError(t, err)
		require.Empty(t, ids)
	})

	// A broken chain must not return even a partial match for the inner drive.
	top, err = fs.DirByID(top.ID())
	require.NoError(t, err)
	require.NoError(t, couchdb.DeleteDoc(inst, top))
	roots, err = LoadOwnedDriveRoots(inst)
	require.NoError(t, err)
	ids, err := roots.DriveIDsContaining(top.ID())
	require.ErrorIs(t, err, os.ErrNotExist)
	require.Nil(t, ids)
	ids, err = roots.DriveIDsContaining(sub.ID())
	require.ErrorIs(t, err, vfs.ErrParentDoesNotExist)
	require.NotErrorIs(t, err, os.ErrNotExist)
	require.Nil(t, ids)

	// Replace the deleted index entry without touching the in-memory filesystem.
	replacement, err := vfs.NewDirDocWithPath("team", consts.RootDirID, "/", nil)
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateDoc(inst, replacement))
	require.Equal(t, top.Fullpath, replacement.Fullpath)
	require.NotEqual(t, top.ID(), replacement.ID())
	roots, err = LoadOwnedDriveRoots(inst)
	require.NoError(t, err)
	ids, err = roots.DriveIDsContaining(replacement.ID())
	require.NoError(t, err)
	require.Empty(t, ids)

	// A batch with no drives still verifies the parent chain.
	outer.Active, inner.Active = false, false
	require.NoError(t, couchdb.UpdateDoc(inst, outer))
	require.NoError(t, couchdb.UpdateDoc(inst, inner))
	roots, err = LoadOwnedDriveRoots(inst)
	require.NoError(t, err)
	ids, err = roots.DriveIDsContaining(sub.ID())
	require.ErrorIs(t, err, vfs.ErrParentDoesNotExist)
	require.Nil(t, ids)

	sub.DirID = sub.ID()
	require.NoError(t, couchdb.UpdateDoc(inst, sub))
	roots, err = LoadOwnedDriveRoots(inst)
	require.NoError(t, err)
	_, err = roots.DriveIDsContaining(sub.ID())
	require.ErrorIs(t, err, vfs.ErrIllegalPath)
}

type recordingOwnedDriveIndexer struct {
	vfs.Indexer
	reads []string
}

func (index *recordingOwnedDriveIndexer) DirByID(id string) (*vfs.DirDoc, error) {
	index.reads = append(index.reads, id)
	return index.Indexer.DirByID(id)
}

func TestOwnedDriveRootsTrash(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	fs := inst.VFS()
	top := createTree(t, fs, H{"team/": H{"nested/": H{"sub/": H{}}}}, consts.RootDirID)
	nested, err := fs.DirByPath("/team/nested")
	require.NoError(t, err)
	sub, err := fs.DirByPath("/team/nested/sub")
	require.NoError(t, err)

	// RestorePath alone also marks trash, even if the parent still points to a live directory.
	marker := createTree(t, fs, H{"marker/": H{}}, consts.RootDirID)
	marker.RestorePath = "/"
	require.NoError(t, couchdb.UpdateDoc(inst, marker))
	roots, err := LoadOwnedDriveRoots(inst)
	require.NoError(t, err)
	for _, id := range []string{consts.TrashDirID, marker.ID()} {
		ids, err := roots.DriveIDsContaining(id)
		require.ErrorIs(t, err, ErrTrashedFile)
		require.Nil(t, ids)
	}

	// Leave the drive active by omitting the reference that trashing would revoke.
	inner := &Sharing{
		Active: true, Owner: true, Drive: true, DriveRootType: DriveRootTypeDirectory,
		Rules: []Rule{{DocType: consts.Files, Values: []string{nested.ID()}}},
	}
	require.NoError(t, couchdb.CreateDoc(inst, inner))
	roots, err = LoadOwnedDriveRoots(inst)
	require.NoError(t, err)
	ids, err := roots.DriveIDsContaining(sub.ID())
	require.NoError(t, err)
	require.Equal(t, []string{inner.ID()}, ids)

	_, err = vfs.TrashDir(fs, top)
	require.NoError(t, err)
	roots, err = LoadOwnedDriveRoots(inst)
	require.NoError(t, err)
	for _, id := range []string{top.ID(), sub.ID()} {
		ids, err := roots.DriveIDsContaining(id)
		require.ErrorIs(t, err, ErrTrashedFile)
		require.Nil(t, ids)
	}
}

func TestOwnedDriveRootsPages(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	root := createTree(t, inst.VFS(), H{"drive/": H{}}, consts.RootDirID)
	var docs []interface{}
	var want []string
	for i := 0; i < 1001; i++ {
		id := fmt.Sprintf("drive-%04d", i)
		docs = append(docs, &Sharing{
			SID: id, Active: true, Owner: true, Drive: true,
			Rules: []Rule{{DocType: consts.Files, Values: []string{root.ID()}}},
		})
		want = append(want, id)
	}
	// File drives are not folder roots and do not need a directory rule.
	require.NoError(t, couchdb.CreateDoc(inst, &Sharing{Active: true, Owner: true, Drive: true, DriveRootType: DriveRootTypeFile}))
	require.NoError(t, couchdb.BulkUpdateDocs(inst, consts.Sharings, docs, make([]interface{}, len(docs))))
	roots, err := LoadOwnedDriveRoots(inst)
	require.NoError(t, err)
	ids, err := roots.DriveIDsContaining(root.ID())
	require.NoError(t, err)
	require.Equal(t, want, ids)
}

func TestOwnedDriveRootsMalformed(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	for _, sharing := range []Sharing{
		{SID: "missing-rule"},
		{SID: "unknown-root-type", DriveRootType: "unknown", Rules: []Rule{{DocType: consts.Files, Values: []string{consts.RootDirID}}}},
		{SID: "referenced-by-rule", Rules: []Rule{{DocType: consts.Files, Selector: couchdb.SelectorReferencedBy, Values: []string{consts.RootDirID}}}},
	} {
		t.Run(sharing.SID, func(t *testing.T) {
			sharing.Active, sharing.Owner, sharing.Drive = true, true, true
			require.NoError(t, couchdb.CreateNamedDoc(inst, &sharing))
			t.Cleanup(func() { require.NoError(t, couchdb.DeleteDoc(inst, &sharing)) })
			roots, err := LoadOwnedDriveRoots(inst)
			require.ErrorIs(t, err, ErrMalformedDrive)
			require.NotErrorIs(t, err, ErrDriveRootNotFound)
			require.ErrorContains(t, err, sharing.SID)
			require.Nil(t, roots)
		})
	}
}
