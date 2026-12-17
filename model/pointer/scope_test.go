package pointer

import (
	"os"
	"testing"

	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

func TestFileScope(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	fs := inst.VFS()
	dir := func(name string, parent *vfs.DirDoc) *vfs.DirDoc {
		d, err := vfs.NewDirDocWithPath(name, parent.ID(), parent.Fullpath, nil)
		require.NoError(t, err)
		require.NoError(t, couchdb.CreateDoc(inst, d))
		return d
	}
	root, err := fs.DirByID(consts.RootDirID)
	require.NoError(t, err)
	team := dir("team", root)
	sub := dir("sub", team)
	inbox := dir("inbox", root)
	child := dir("child", inbox)
	receivedFolder := dir("received", &vfs.DirDoc{DocID: consts.SharedWithMeDirID, Fullpath: "/Shared with me"})
	drive := &sharing.Sharing{Owner: true, Active: true, Drive: true,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{team.ID()}}}}
	require.NoError(t, couchdb.CreateDoc(inst, drive))
	team.AddReferencedBy(drive.DocReference())
	require.NoError(t, couchdb.UpdateDoc(inst, team))
	received := &sharing.Sharing{Active: true, Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{inbox.ID()}}}}
	require.NoError(t, couchdb.CreateDoc(inst, received))
	inbox.AddReferencedBy(received.DocReference())
	require.NoError(t, couchdb.UpdateDoc(inst, inbox))
	fileDrive := &sharing.Sharing{Active: true, Owner: true, Drive: true, DriveRootType: sharing.DriveRootTypeFile,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{"single-file"}}}}
	require.NoError(t, couchdb.CreateDoc(inst, fileDrive))

	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	for _, tc := range []struct {
		name   string
		parent *vfs.DirDoc
		ref    *sharing.Sharing
		want   string
	}{
		{"personal", root, nil, ScopePersonal},
		{"owned drive", sub, nil, ScopeDrive},
		{"legacy shared folder", child, nil, ScopePersonal},
		{"received under shared with me", receivedFolder, nil, ""},
		{"legacy reference", root, received, ScopePersonal},
		{"legacy reference inside drive", sub, received, ScopeDrive},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &vfs.FileDoc{DocID: tc.name, DirID: tc.parent.ID()}
			if tc.ref != nil {
				f.AddReferencedBy(tc.ref.DocReference())
			}
			got, ok, err := r.FileScope(f)
			require.NoError(t, err)
			require.Equal(t, tc.want != "", ok)
			require.Equal(t, tc.want, got)
		})
	}
	t.Run("past replication does not change current placement", func(t *testing.T) {
		f := &vfs.FileDoc{DocID: "moved", DirID: root.ID()}
		ref := &sharing.SharedRef{
			SID:       consts.Files + "/" + f.ID(),
			Revisions: &sharing.RevsTree{Rev: "1-abc"},
			Infos:     map[string]sharing.SharedInfo{received.ID(): {Removed: true}},
		}
		require.NoError(t, couchdb.CreateNamedDocWithDB(inst, ref))
		got, ok, err := r.FileScope(f)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, ScopePersonal, got)
	})
	t.Run("single file drive with or without reference", func(t *testing.T) {
		f := &vfs.FileDoc{DocID: "single-file", DirID: root.ID()}
		got, ok, err := r.FileScope(f)
		require.NoError(t, err)
		require.False(t, ok)
		require.Empty(t, got)

		f.AddReferencedBy(fileDrive.DocReference())
		got, ok, err = r.FileScope(f)
		require.NoError(t, err)
		require.False(t, ok)
		require.Empty(t, got)
	})
	t.Run("unrelated file drive reference", func(t *testing.T) {
		f := &vfs.FileDoc{DocID: "other", DirID: root.ID()}
		f.AddReferencedBy(fileDrive.DocReference())
		got, ok, err := r.FileScope(f)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, ScopePersonal, got)
	})
	t.Run("trash", func(t *testing.T) {
		f := &vfs.FileDoc{DocID: "trash", DirID: sub.ID(), Trashed: true}
		got, ok, err := r.FileScope(f)
		require.NoError(t, err)
		require.False(t, ok)
		require.Empty(t, got)
		inbox.RestorePath = "/inbox"
		require.NoError(t, couchdb.UpdateDoc(inst, inbox))
		fresh, err := NewScopeResolver(inst)
		require.NoError(t, err)
		got, ok, err = fresh.FileScope(&vfs.FileDoc{DirID: child.ID()})
		require.NoError(t, err)
		require.False(t, ok)
		require.Empty(t, got)
	})
	t.Run("missing parent", func(t *testing.T) {
		got, ok, err := r.FileScope(&vfs.FileDoc{DocID: "orphan", DirID: "missing"})
		require.ErrorIs(t, err, vfs.ErrParentDoesNotExist)
		require.NotErrorIs(t, err, os.ErrNotExist)
		require.False(t, ok)
		require.Empty(t, got)
	})
}
