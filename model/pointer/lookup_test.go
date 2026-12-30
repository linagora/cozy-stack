package pointer

import (
	"fmt"
	"os"
	"testing"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

func TestPointerLookup(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	const mime = "application/vnd.twake.docs"
	file := func(id, parent string) *vfs.FileDoc {
		return &vfs.FileDoc{DocID: id, Type: consts.FileType, DocName: id, DirID: parent,
			Mime: mime, Metadata: vfs.Metadata{"externalId": "doc"}}
	}
	var teamID string
	for _, name := range []string{"team", "project"} {
		dir, err := vfs.NewDirDocWithPath(name, consts.RootDirID, "/", nil)
		require.NoError(t, err)
		require.NoError(t, couchdb.CreateDoc(inst, dir))
		if name == "team" {
			teamID = dir.ID()
		}
		drive := &sharing.Sharing{Owner: true, Active: true, Drive: true,
			Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{dir.ID()}}}}
		require.NoError(t, couchdb.CreateDoc(inst, drive))
		require.NoError(t, couchdb.CreateNamedDoc(inst, file(name, dir.ID())))
	}
	// The personal original sorts after a full page of pending copies.
	for i := range 100 {
		copyFile := file(fmt.Sprintf("copy-%03d", i), consts.RootDirID)
		copyFile.Metadata["externalCopyOf"] = "personal"
		require.NoError(t, couchdb.CreateNamedDoc(inst, copyFile))
	}
	require.NoError(t, couchdb.CreateNamedDoc(inst, file("personal", consts.RootDirID)))
	other := file("other", consts.RootDirID)
	other.Metadata["externalId"] = "different"
	require.NoError(t, couchdb.CreateNamedDoc(inst, other))
	otherApp := file("other-app", consts.RootDirID)
	otherApp.Mime = "text/plain"
	require.NoError(t, couchdb.CreateNamedDoc(inst, otherApp))
	require.NoError(t, couchdb.CreateNamedDoc(inst, file("received", consts.SharedWithMeDirID)))
	trashed := file("trashed", consts.TrashDirID)
	trashed.Trashed = true
	require.NoError(t, couchdb.CreateNamedDoc(inst, trashed))
	single := &sharing.Sharing{Owner: true, Active: true, Drive: true, DriveRootType: sharing.DriveRootTypeFile,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{"single-file"}}}}
	require.NoError(t, couchdb.CreateDoc(inst, single))
	require.NoError(t, couchdb.CreateNamedDoc(inst, file("single-file", consts.RootDirID)))

	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	for _, tc := range []struct {
		scope string
		want  []string
	}{
		{ScopePersonal, []string{"personal"}},
		{ScopeDrive, []string{"team", "project"}},
	} {
		matches, err := r.FindByExternalID(mime, "doc", tc.scope)
		require.NoError(t, err)
		var ids []string
		for _, match := range matches {
			ids = append(ids, match.ID())
		}
		require.ElementsMatch(t, tc.want, ids)
	}
	matches, err := r.FindByExternalID(mime, "absent", ScopePersonal)
	require.NoError(t, err)
	require.Empty(t, matches)
	_, err = r.FindByExternalID(mime, "doc", "")
	require.Error(t, err)

	for _, tc := range []struct {
		name  string
		item  BatchItem
		scope string
		ids   []string
	}{
		{"default personal", BatchItem{Op: OpRemove}, ScopePersonal, []string{"personal"}},
		{"remove ignores destination", BatchItem{Op: OpRemove, DirID: teamID}, ScopePersonal, []string{"personal"}},
		{"ensure in batch folder", BatchItem{Op: OpEnsure}, ScopePersonal, []string{"personal"}},
		{"explicit scope before destination", BatchItem{Op: OpEnsure, Scope: ScopePersonal, DirID: teamID}, ScopePersonal, []string{"personal"}},
		{"member skips missing destination", BatchItem{Op: OpEnsure, MemberHost: "alice.example.net", DirID: "missing"}, ScopeDrive, []string{"team", "project"}},
		{"personal destination", BatchItem{Op: OpEnsure, DirID: consts.RootDirID}, ScopePersonal, []string{"personal"}},
		{"drive destination", BatchItem{Op: OpEnsure, DirID: teamID}, ScopeDrive, []string{"team", "project"}},
		{"member before destination", BatchItem{Op: OpEnsure, MemberHost: "alice.example.net", DirID: consts.RootDirID}, ScopeDrive, []string{"team", "project"}},
		{"member", BatchItem{Op: OpTrash, MemberHost: "alice.example.net"}, ScopeDrive, []string{"team", "project"}},
		{"explicit scope before member", BatchItem{Op: OpRestore, Scope: ScopePersonal, MemberHost: "alice.example.net"}, ScopePersonal, []string{"personal"}},
		{"exact before scope", BatchItem{Op: OpRemove, FileID: "team", Scope: ScopePersonal}, ScopeDrive, []string{"team"}},
		{"no substitution", BatchItem{Op: OpRemove, FileID: "missing"}, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.item.DocExternalID = "doc"
			files, scope, err := r.FindByItem(mime, &tc.item)
			require.NoError(t, err)
			require.Equal(t, tc.scope, scope)
			var ids []string
			for _, f := range files {
				ids = append(ids, f.ID())
			}
			require.ElementsMatch(t, tc.ids, ids)
		})
	}
	for dirID, want := range map[string]error{"missing": os.ErrNotExist, consts.TrashDirID: sharing.ErrTrashedFile, consts.SharedWithMeDirID: sharing.ErrReservedSharingFolder} {
		item := BatchItem{Op: OpEnsure, DirID: dirID, DocExternalID: "doc"}
		files, scope, err := r.FindByItem(mime, &item)
		require.ErrorIs(t, err, want, item)
		require.ErrorContains(t, err, fmt.Sprintf("pointer destination %q", dirID))
		require.Empty(t, scope)
		require.Empty(t, files)
	}
	t.Run("sync is not a single document lookup", func(t *testing.T) {
		files, scope, err := r.FindByItem(mime, &BatchItem{Op: OpSync, FileID: "personal", DocExternalID: "doc"})
		require.Error(t, err)
		require.Empty(t, scope)
		require.Empty(t, files)
	})

	t.Run("by file ID", func(t *testing.T) {
		for id, wantScope := range map[string]string{
			"personal": ScopePersonal, "team": ScopeDrive, "project": ScopeDrive,
		} {
			match, scope, err := r.FindByFileID(mime, "doc", id)
			require.NoError(t, err)
			require.NotNil(t, match)
			require.Equal(t, id, match.ID())
			require.Equal(t, wantScope, scope)
		}
		removed := file("removed", consts.RootDirID)
		require.NoError(t, couchdb.CreateNamedDoc(inst, removed))
		require.NoError(t, couchdb.DeleteDoc(inst, removed))
		for _, id := range []string{"missing", "removed", "other", "other-app", "copy-000", "trashed", "single-file", consts.RootDirID} {
			match, scope, err := r.FindByFileID(mime, "doc", id)
			require.NoError(t, err, id)
			require.Nil(t, match, id)
			require.Empty(t, scope, id)
		}
		_, _, err := r.FindByFileID(mime, "doc", "")
		require.Error(t, err)
	})

	t.Run("missing files database", func(t *testing.T) {
		missing := &ScopeResolver{inst: &instance.Instance{Domain: "missing-" + inst.DBPrefix()}}
		match, scope, err := missing.FindByFileID(mime, "doc", "personal")
		require.True(t, couchdb.IsNoDatabaseError(err), "got %v", err)
		require.Nil(t, match)
		require.Empty(t, scope)
	})

	page, err := r.documentPage(mime, "doc", "", legacyDocumentLookup)
	require.NoError(t, err)
	require.Len(t, page, 100)
	last := page[len(page)-1]
	require.Equal(t, "copy-099", last.ID())
	require.NoError(t, couchdb.DeleteDoc(inst, last))
	next, err := r.documentPage(mime, "doc", last.ID(), legacyDocumentLookup)
	require.NoError(t, err)
	require.NotEmpty(t, next)
	require.Equal(t, "personal", next[0].ID())

	t.Run("exact bytes after CouchDB collation", func(t *testing.T) {
		f := file("collation", consts.RootDirID)
		f.Metadata["externalId"] = "i\u200bd"
		require.NoError(t, couchdb.CreateNamedDoc(inst, f))
		page, err := r.documentPage(mime, "id", "", legacyDocumentLookup)
		require.NoError(t, err)
		require.Len(t, page, 1)
		require.Equal(t, f.ID(), page[0].ID())
		matches, err := r.FindByExternalID(mime, "id", ScopePersonal)
		require.NoError(t, err)
		require.Empty(t, matches)
	})

	t.Run("exact file type after CouchDB collation", func(t *testing.T) {
		const externalID = "legacy-file-type"
		canonical := file("canonical-type", consts.RootDirID)
		canonical.Metadata["externalId"] = externalID
		noncanonical := file("noncanonical-type", consts.RootDirID)
		noncanonical.Metadata["externalId"] = externalID
		noncanonical.Type = "fi\u200ble"
		require.NoError(t, couchdb.CreateNamedDoc(inst, canonical))
		require.NoError(t, couchdb.CreateNamedDoc(inst, noncanonical))

		page, err := r.documentPage(mime, externalID, "", legacyDocumentLookup)
		require.NoError(t, err)
		var ids []string
		for _, f := range page {
			ids = append(ids, f.ID())
		}
		require.ElementsMatch(t, []string{canonical.ID(), noncanonical.ID()}, ids)

		matches, err := r.FindByExternalID(mime, externalID, ScopePersonal)
		require.NoError(t, err)
		require.Len(t, matches, 1)
		require.Equal(t, canonical.ID(), matches[0].ID())
	})

	t.Run("broken paths in reserved folders keep eligible matches", func(t *testing.T) {
		for i, reservedID := range []string{consts.SharedWithMeDirID, consts.NoLongerSharedDirID} {
			// The child path has been rewritten but its parent's rename was not stored.
			parent := &vfs.DirDoc{Type: consts.DirType, DocName: "before", DirID: reservedID, Fullpath: "/reserved/before"}
			require.NoError(t, couchdb.CreateDoc(inst, parent))
			child := &vfs.DirDoc{Type: consts.DirType, DocName: "child", DirID: parent.ID(), Fullpath: "/reserved/after/child"}
			require.NoError(t, couchdb.CreateDoc(inst, child))
			id := fmt.Sprintf("zz-reserved-%d", i)
			require.NoError(t, couchdb.CreateNamedDoc(inst, file(id, child.ID())))
			item := BatchItem{Op: OpEnsure, DirID: child.ID(), DocExternalID: "doc"}
			_, _, err := r.FindByItem(mime, &item)
			require.ErrorIs(t, err, sharing.ErrReservedSharingFolder)
		}
		matches, err := r.FindByExternalID(mime, "doc", ScopePersonal)
		require.NoError(t, err)
		require.Len(t, matches, 1)
		require.Equal(t, "personal", matches[0].ID())
	})

	// A later failure must not turn a partial result into a successful lookup.
	require.NoError(t, couchdb.CreateNamedDoc(inst, file("zz-orphan", "missing")))
	r, err = NewScopeResolver(inst)
	require.NoError(t, err)
	match, scope, err := r.FindByFileID(mime, "doc", "zz-orphan")
	require.ErrorIs(t, err, vfs.ErrParentDoesNotExist)
	require.Nil(t, match)
	require.Empty(t, scope)
	matches, err = r.FindByExternalID(mime, "doc", ScopePersonal)
	require.ErrorIs(t, err, vfs.ErrParentDoesNotExist)
	require.ErrorContains(t, err, "zz-orphan")
	require.Empty(t, matches)
}
