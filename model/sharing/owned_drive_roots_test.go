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
	missingInst := &instance.Instance{Domain: "missing-" + inst.Domain}
	missing, err := LoadOwnedDriveRoots(missingInst)
	require.True(t, couchdb.IsNoDatabaseError(err), "%v", err)
	require.Nil(t, missing)
	_, err = DriveDirectoryAncestry(missingInst, consts.RootDirID)
	require.True(t, couchdb.IsNoDatabaseError(err), "%v", err)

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

	t.Run("CachedParentAfterRename", func(t *testing.T) {
		parent := createTree(t, fs, H{"before/": H{}}, consts.RootDirID)
		folder := createTree(t, fs, H{"inside/": H{}}, parent.ID())
		first := createActiveDirSharing(t, inst, parent.ID())
		second := createActiveDirSharing(t, inst, folder.ID())
		t.Cleanup(func() {
			require.NoError(t, couchdb.DeleteDoc(inst, first))
			require.NoError(t, couchdb.DeleteDoc(inst, second))
		})
		batch, err := LoadOwnedDriveRoots(inst)
		require.NoError(t, err)
		_, err = batch.DriveIDsContaining(folder.ID())
		require.NoError(t, err)

		current, err := fs.DirByID(parent.ID())
		require.NoError(t, err)
		name := "after"
		_, err = vfs.ModifyDirMetadata(fs, current, &vfs.DocPatch{Name: &name})
		require.NoError(t, err)
		child := createTree(t, fs, H{"first/": H{}}, folder.ID())
		reads := recordDriveDirectoryReads(batch)
		ids, err := batch.DriveIDsContaining(child.ID())
		require.NoError(t, err)
		require.ElementsMatch(t, []string{first.ID(), second.ID()}, ids)
		require.Equal(t, []string{child.ID(), folder.ID(), parent.ID()}, *reads)

		*reads = nil
		sibling := createTree(t, fs, H{"second/": H{}}, folder.ID())
		again, err := batch.DriveIDsContaining(sibling.ID())
		require.NoError(t, err)
		require.Equal(t, ids, again)
		require.Equal(t, []string{sibling.ID()}, *reads)
	})

	t.Run("ValidateCachedParent", func(t *testing.T) {
		batch, err := LoadOwnedDriveRoots(inst)
		require.NoError(t, err)
		_, err = batch.DriveIDsContaining(nested.ID())
		require.NoError(t, err)
		child := createTree(t, fs, H{"child/": H{}}, nested.ID())
		original := child.Fullpath
		child.Fullpath = "/wrong/child"
		require.NoError(t, couchdb.UpdateDoc(inst, child))
		ids, err := batch.DriveIDsContaining(child.ID())
		require.ErrorIs(t, err, vfs.ErrIllegalPath)
		require.Empty(t, ids)
		_, err = DriveDirectoryAncestry(inst, child.ID())
		require.ErrorIs(t, err, vfs.ErrIllegalPath)

		child.DocName = "a/b"
		child.Fullpath = nested.Fullpath + "/a/b"
		require.NoError(t, couchdb.UpdateDoc(inst, child))
		_, err = batch.DriveIDsContaining(child.ID())
		require.ErrorIs(t, err, vfs.ErrIllegalPath)

		child.DocName = "child"
		child.Fullpath = original
		require.NoError(t, couchdb.UpdateDoc(inst, child))
		ids, err = batch.DriveIDsContaining(child.ID())
		require.NoError(t, err)
		require.Equal(t, both, ids)

		child.Fullpath = vfs.TrashDirName + "/child"
		require.NoError(t, couchdb.UpdateDoc(inst, child))
		_, err = DriveDirectoryAncestry(inst, child.ID())
		require.ErrorIs(t, err, ErrTrashedFile)
		fresh, err := LoadOwnedDriveRoots(inst)
		require.NoError(t, err)
		_, err = fresh.DriveIDsContaining(child.ID())
		require.ErrorIs(t, err, ErrTrashedFile)
	})

	t.Run("CacheAndMove", func(t *testing.T) {
		sibling := createTree(t, fs, H{"sibling/": H{}}, nested.ID())
		batch, err := LoadOwnedDriveRoots(inst)
		require.NoError(t, err)
		reads := recordDriveDirectoryReads(batch)

		ids, err := batch.DriveIDsContaining(sub.ID())
		require.NoError(t, err)
		require.Equal(t, both, ids)
		require.Equal(t, []string{sub.ID(), nested.ID(), top.ID(), consts.RootDirID}, *reads)
		ids[0] = "changed by caller"

		*reads = nil
		ids, err = batch.DriveIDsContaining(sub.ID())
		require.NoError(t, err)
		require.Equal(t, both, ids)
		ids, err = batch.DriveIDsContaining(sibling.ID())
		require.NoError(t, err)
		require.Equal(t, both, ids)
		ids, err = batch.DriveIDsContaining(other.ID())
		require.NoError(t, err)
		require.Empty(t, ids)
		require.Equal(t, []string{sibling.ID(), other.ID()}, *reads)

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

	for _, id := range []string{consts.SharedWithMeDirID, consts.NoLongerSharedDirID} {
		_, err := roots.DriveIDsContaining(id)
		require.ErrorIs(t, err, ErrReservedSharingFolder)
		_, err = DriveDirectoryAncestry(inst, id)
		require.ErrorIs(t, err, ErrReservedSharingFolder)
	}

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
	require.Empty(t, roots.byRoot)
	require.Empty(t, roots.fileRoots)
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

func recordDriveDirectoryReads(roots *OwnedDriveRoots) *[]string {
	var reads []string
	dirByID := roots.dirByID
	roots.dirByID = func(id string) (*vfs.DirDoc, error) {
		reads = append(reads, id)
		return dirByID(id)
	}
	return &reads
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
