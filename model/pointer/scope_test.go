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
	drive := &sharing.Sharing{Owner: true, Active: true, Drive: true,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{team.ID()}}}}
	require.NoError(t, couchdb.CreateDoc(inst, drive))
	received := &sharing.Sharing{Active: true, Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{inbox.ID()}}}}
	require.NoError(t, couchdb.CreateDoc(inst, received))
	inbox.AddReferencedBy(received.DocReference())
	require.NoError(t, couchdb.UpdateDoc(inst, inbox))
	own := &sharing.Sharing{Active: true, Owner: true}
	require.NoError(t, couchdb.CreateDoc(inst, own))
	inactive := &sharing.Sharing{}
	require.NoError(t, couchdb.CreateDoc(inst, inactive))
	fileDrive := &sharing.Sharing{Active: true, Owner: true, Drive: true, DriveRootType: sharing.DriveRootTypeFile,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{"candidate"}}}}
	require.NoError(t, couchdb.CreateDoc(inst, fileDrive))

	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	// A folder lookup caches drive IDs, not the received share on its parent.
	ids, err := r.roots.DriveIDsContaining(child.ID())
	require.NoError(t, err)
	require.Empty(t, ids)
	for _, tc := range []struct {
		name   string
		parent *vfs.DirDoc
		ref    *sharing.Sharing
		want   string
	}{
		{"personal", root, nil, ScopePersonal},
		{"owned drive", sub, nil, ScopeDrive},
		{"owner original", root, own, ScopePersonal},
		{"inactive share", root, inactive, ScopePersonal},
		{"received folder", child, nil, ""},
		{"received file", root, received, ""},
		{"received inside drive", sub, received, ""},
		{"single file drive", root, fileDrive, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &vfs.FileDoc{DocID: "candidate", DirID: tc.parent.ID()}
			if tc.ref != nil {
				f.AddReferencedBy(tc.ref.DocReference())
			}
			got, err := r.FileScope(f)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
	t.Run("unrelated file drive reference", func(t *testing.T) {
		f := &vfs.FileDoc{DocID: "other", DirID: root.ID()}
		f.AddReferencedBy(fileDrive.DocReference())
		got, err := r.FileScope(f)
		require.NoError(t, err)
		require.Equal(t, ScopePersonal, got)
	})
	t.Run("replica outside received folder", func(t *testing.T) {
		f := &vfs.FileDoc{DocID: "copy", DirID: root.ID()}
		ref := &sharing.SharedRef{
			SID:       consts.Files + "/" + f.ID(),
			Revisions: &sharing.RevsTree{Rev: "1-abc"},
			Infos:     map[string]sharing.SharedInfo{received.ID(): {}},
		}
		require.NoError(t, couchdb.CreateNamedDocWithDB(inst, ref))
		eventDoc := func(parent, rev string) couchdb.JSONDoc {
			return couchdb.JSONDoc{M: map[string]interface{}{
				"_id": f.ID(), "_rev": rev, "dir_id": parent, "type": consts.FileType,
			}}
		}
		old := eventDoc(child.ID(), "1-abc")
		msg := sharing.TrackMessage{SharingID: received.ID(), DocType: consts.Files}
		evt := sharing.TrackEvent{Verb: "UPDATED", OldDoc: &old, Doc: eventDoc(f.DirID, "2-def")}
		require.NoError(t, sharing.UpdateShared(inst, msg, evt))
		var tracked sharing.SharedRef
		require.NoError(t, couchdb.GetDoc(inst, consts.Shared, ref.SID, &tracked))
		require.True(t, tracked.Infos[received.ID()].Removed)
		got, err := r.FileScope(f)
		require.NoError(t, err)
		require.Empty(t, got)
	})
	t.Run("trash", func(t *testing.T) {
		f := &vfs.FileDoc{DocID: "trash", DirID: sub.ID(), Trashed: true}
		got, err := r.FileScope(f)
		require.NoError(t, err)
		require.Empty(t, got)
		inbox.RestorePath = "/inbox"
		require.NoError(t, couchdb.UpdateDoc(inst, inbox))
		_, _, err = r.roots.LiveFileRoots(&vfs.FileDoc{DirID: child.ID()})
		require.ErrorIs(t, err, sharing.ErrTrashedFile)
	})
	t.Run("unknown sharing", func(t *testing.T) {
		f := &vfs.FileDoc{DocID: "unknown", DirID: root.ID()}
		f.AddReferencedBy(received.DocReference())
		f.AddReferencedBy(couchdb.DocReference{Type: consts.Sharings, ID: "missing"})
		got, err := r.FileScope(f)
		require.Error(t, err)
		require.Empty(t, got)
	})
	t.Run("missing parent", func(t *testing.T) {
		got, err := r.FileScope(&vfs.FileDoc{DocID: "orphan", DirID: "missing"})
		require.ErrorIs(t, err, os.ErrNotExist)
		require.Empty(t, got)
	})
}
