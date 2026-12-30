package pointer

import (
	"fmt"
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

func TestFindTrustedByExternalID(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	const mime = "application/vnd.twake.docs"
	save := func(t *testing.T, id, parent, mime string, identity *vfs.Pointer, metadata vfs.Metadata) {
		t.Helper()
		// Populate already-trusted records directly: ordinary VFS creates strip Pointer.
		file := &vfs.FileDoc{DocID: id, Type: consts.FileType, DocName: id, DirID: parent,
			Trashed: parent == consts.TrashDirID, Mime: mime, Pointer: identity, Metadata: metadata}
		require.NoError(t, couchdb.CreateNamedDoc(inst, file))
	}
	trusted := &vfs.Pointer{ExternalID: "doc"}
	wantPersonal := []string{"personal-with-ordinary-metadata"}
	for i := range 101 {
		id := fmt.Sprintf("personal-%03d", i)
		save(t, id, consts.RootDirID, mime, trusted, nil)
		wantPersonal = append(wantPersonal, id)
	}
	save(t, "personal-with-ordinary-metadata", consts.RootDirID, mime, trusted,
		vfs.Metadata{"externalId": "other", "externalCopyOf": "ordinary data"})
	wantDrive := []string{"team", "other-team"}
	for _, name := range wantDrive {
		root, err := vfs.NewDirDocWithPath(name, consts.RootDirID, "/", nil)
		require.NoError(t, err)
		require.NoError(t, couchdb.CreateDoc(inst, root))
		drive := &sharing.Sharing{Owner: true, Active: true, Drive: true,
			Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{root.ID()}}}}
		require.NoError(t, couchdb.CreateDoc(inst, drive))
		save(t, name, root.ID(), mime, trusted, nil)
	}
	save(t, "legacy", consts.RootDirID, mime, nil, vfs.Metadata{"externalId": "doc"})
	save(t, "wrong-identity", consts.RootDirID, mime, &vfs.Pointer{ExternalID: "other"}, nil)
	save(t, "wrong-mime", consts.RootDirID, "text/plain", trusted, nil)
	save(t, "pending-copy", consts.RootDirID, mime, &vfs.Pointer{ExternalID: "doc", CopyOf: "personal-000"}, nil)
	save(t, "trashed", consts.TrashDirID, mime, trusted, nil)
	save(t, "received", consts.SharedWithMeDirID, mime, trusted, nil)
	// CouchDB can collate these two strings as equal, but their identities differ.
	save(t, "different-bytes", consts.RootDirID, mime, &vfs.Pointer{ExternalID: "d\u200boc"}, nil)
	require.NoError(t, couchdb.CreateNamedDoc(inst, &vfs.FileDoc{
		DocID: "different-type", DocName: "different-type", Type: "fi\u200ble",
		DirID: consts.RootDirID, Mime: mime, Pointer: trusted,
	}))

	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	assertIDs := func(t *testing.T, got []*vfs.FileDoc, want []string) {
		t.Helper()
		var ids []string
		for _, f := range got {
			ids = append(ids, f.ID())
		}
		require.ElementsMatch(t, want, ids)
	}
	hasIndex := func(t *testing.T, name string) bool {
		t.Helper()
		id := "_design/" + name
		var docs []couchdb.DesignDoc
		require.NoError(t, couchdb.GetDesignDocs(inst, consts.Files, &couchdb.AllDocsRequest{Keys: []string{id}}, &docs))
		return len(docs) == 1 && docs[0].ID == id
	}
	trustedIndex := couchdb.TrustedPointerFilesIndex.Request.DDoc
	legacyIndex := couchdb.LegacyPointerFilesIndex.Request.DDoc
	require.False(t, hasIndex(t, trustedIndex))
	require.False(t, hasIndex(t, legacyIndex))
	t.Run("all live personal candidates across pages", func(t *testing.T) {
		matches, err := r.FindTrustedByExternalID(mime, "doc", ScopePersonal)
		require.NoError(t, err)
		assertIDs(t, matches, wantPersonal)
		require.True(t, hasIndex(t, trustedIndex))
		require.False(t, hasIndex(t, legacyIndex))

		page, err := r.documentPage(mime, "doc", "", trustedDocumentLookup)
		require.NoError(t, err)
		ids := make([]string, 0, len(page))
		for _, file := range page {
			ids = append(ids, file.ID())
		}
		require.Contains(t, ids, "different-bytes")
		require.Contains(t, ids, "different-type")
	})
	t.Run("multiple owned drives in scope", func(t *testing.T) {
		matches, err := r.FindTrustedByExternalID(mime, "doc", ScopeDrive)
		require.NoError(t, err)
		assertIDs(t, matches, wantDrive)
	})
	t.Run("legacy discovery remains separate", func(t *testing.T) {
		matches, err := r.FindByExternalID(mime, "doc", ScopePersonal)
		require.NoError(t, err)
		assertIDs(t, matches, []string{"legacy"})
		require.True(t, hasIndex(t, legacyIndex))
	})
	t.Run("miss and invalid scope", func(t *testing.T) {
		matches, err := r.FindTrustedByExternalID(mime, "absent", ScopePersonal)
		require.NoError(t, err)
		require.Empty(t, matches)
		_, err = r.FindTrustedByExternalID(mime, "doc", "")
		require.Error(t, err)
	})
	t.Run("later ancestry error discards earlier pages", func(t *testing.T) {
		save(t, "zz-orphan", "missing-parent", mime, trusted, nil)
		matches, err := r.FindTrustedByExternalID(mime, "doc", ScopePersonal)
		require.ErrorIs(t, err, vfs.ErrParentDoesNotExist)
		require.ErrorContains(t, err, "zz-orphan")
		require.Empty(t, matches)
	})
	t.Run("missing database is not a miss", func(t *testing.T) {
		missing := &ScopeResolver{inst: &instance.Instance{Domain: "missing-" + inst.DBPrefix()}}
		matches, err := missing.FindTrustedByExternalID(mime, "doc", ScopePersonal)
		require.True(t, couchdb.IsNoDatabaseError(err), "got %v", err)
		require.Empty(t, matches)
	})
}
