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
	team.AddReferencedBy(drive.DocReference())
	require.NoError(t, couchdb.UpdateDoc(inst, team))
	received := &sharing.Sharing{Active: true, Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{inbox.ID()}}}}
	require.NoError(t, couchdb.CreateDoc(inst, received))
	inbox.AddReferencedBy(received.DocReference())
	require.NoError(t, couchdb.UpdateDoc(inst, inbox))
	own := &sharing.Sharing{Active: true, Owner: true}
	require.NoError(t, couchdb.CreateDoc(inst, own))
	inactive := &sharing.Sharing{}
	require.NoError(t, couchdb.CreateDoc(inst, inactive))
	fileDrive := &sharing.Sharing{Active: true, Owner: true, Drive: true, DriveRootType: sharing.DriveRootTypeFile,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{"single-file"}}}}
	require.NoError(t, couchdb.CreateDoc(inst, fileDrive))

	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	// Warming the folder cache must preserve the received share on its parent.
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
	t.Run("origin in owned two-way sharing", func(t *testing.T) {
		f := &vfs.FileDoc{DocID: "two-way", DirID: root.ID()}
		f.CozyMetadata = &vfs.FilesCozyMetadata{CreatedOn: "https://bob.example.net/"}
		f.AddReferencedBy(own.DocReference())
		got, ok, err := r.FileScope(f)
		require.NoError(t, err)
		require.False(t, ok)
		require.Empty(t, got)

		oldDomain := inst.OldDomain
		defer func() { inst.OldDomain = oldDomain }()
		inst.OldDomain = "bob.example.net"
		got, ok, err = r.FileScope(f)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, ScopePersonal, got)

		f.CozyMetadata.CreatedOn = "https://" + inst.Domain + "/"
		got, ok, err = r.FileScope(f)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, ScopePersonal, got)
	})
	t.Run("recipient creation tracked outside the shared folder", func(t *testing.T) {
		f := &vfs.FileDoc{DocID: "replicated", DirID: root.ID()}
		f.CozyMetadata = &vfs.FilesCozyMetadata{CreatedOn: "https://bob.example.net/"}
		ref := &sharing.SharedRef{
			SID:       consts.Files + "/" + f.ID(),
			Revisions: &sharing.RevsTree{Rev: "1-abc"},
			Infos:     map[string]sharing.SharedInfo{own.ID(): {Removed: true}},
		}
		require.NoError(t, couchdb.CreateNamedDocWithDB(inst, ref))
		got, ok, err := r.FileScope(f)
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
		got, ok, err := r.FileScope(f)
		require.NoError(t, err)
		require.False(t, ok)
		require.Empty(t, got)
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
		_, _, err = fresh.roots.FileSharingIDs(&vfs.FileDoc{DirID: child.ID()})
		require.ErrorIs(t, err, sharing.ErrTrashedFile)
	})
	t.Run("unknown sharing on ancestor", func(t *testing.T) {
		parent := dir("stale", root)
		parent.AddReferencedBy(couchdb.DocReference{Type: consts.Sharings, ID: "missing"})
		require.NoError(t, couchdb.UpdateDoc(inst, parent))
		f := &vfs.FileDoc{DocID: "unknown", DirID: parent.ID()}
		got, ok, err := r.FileScope(f)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, ScopePersonal, got)

		f.AddReferencedBy(received.DocReference())
		got, ok, err = r.FileScope(f)
		require.NoError(t, err)
		require.False(t, ok)
		require.Empty(t, got)
	})
	t.Run("sharing role lasts one batch", func(t *testing.T) {
		s := &sharing.Sharing{Active: true}
		require.NoError(t, couchdb.CreateDoc(inst, s))
		f := &vfs.FileDoc{DocID: "first", DirID: root.ID()}
		f.AddReferencedBy(s.DocReference())
		_, ok, err := r.FileScope(f)
		require.NoError(t, err)
		require.False(t, ok)

		// Simulate a concurrent change after the batch read the sharing.
		s.Active = false
		require.NoError(t, couchdb.UpdateDoc(inst, s))
		f.DocID = "second"
		_, ok, err = r.FileScope(f)
		require.NoError(t, err)
		require.False(t, ok)

		fresh, err := NewScopeResolver(inst)
		require.NoError(t, err)
		got, ok, err := fresh.FileScope(f)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, ScopePersonal, got)
	})
	t.Run("missing parent", func(t *testing.T) {
		got, ok, err := r.FileScope(&vfs.FileDoc{DocID: "orphan", DirID: "missing"})
		require.ErrorIs(t, err, os.ErrNotExist)
		require.False(t, ok)
		require.Empty(t, got)
	})
}
