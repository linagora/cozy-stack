package pointer

import (
	"testing"

	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

func TestFindTrustedByFileID(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	const mime = "application/vnd.twake.docs"
	team, err := vfs.NewDirDocWithPath("team", consts.RootDirID, "/", nil)
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateDoc(inst, team))
	drive := &sharing.Sharing{Owner: true, Active: true, Drive: true,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{team.ID()}}}}
	require.NoError(t, couchdb.CreateDoc(inst, drive))

	file := func(id, parent string, identity *vfs.Pointer) *vfs.FileDoc {
		return &vfs.FileDoc{DocID: id, Type: consts.FileType, DocName: id, DirID: parent,
			Mime: mime, Pointer: identity, Metadata: vfs.Metadata{"externalId": "doc"}}
	}
	trusted := &vfs.Pointer{ExternalID: "doc"}
	personal := file("personal", consts.RootDirID, trusted)
	delete(personal.Metadata, "externalId")
	shared := file("shared", team.ID(), trusted)
	shared.Metadata["externalId"] = "different"
	shared.Metadata["externalCopyOf"] = "ordinary user data"
	trashed := file("trashed", consts.TrashDirID, trusted)
	trashed.Trashed = true
	for _, fixture := range []*vfs.FileDoc{
		personal, shared, trashed,
		file("legacy", consts.RootDirID, nil),
		file("other-identity", consts.RootDirID, &vfs.Pointer{ExternalID: "different"}),
		file("pending-copy", consts.RootDirID, &vfs.Pointer{ExternalID: "doc", CopyOf: personal.ID()}),
		file("shared-with-me", consts.SharedWithMeDirID, trusted),
		file("orphan", "missing-parent", trusted),
	} {
		// These fixtures represent already-trusted records; ordinary VFS creates strip Pointer.
		require.NoError(t, couchdb.CreateNamedDoc(inst, fixture))
	}
	resolver, err := NewScopeResolver(inst)
	require.NoError(t, err)
	for _, tc := range []struct{ id, scope string }{{personal.ID(), ScopePersonal}, {shared.ID(), ScopeDrive}} {
		t.Run(tc.id, func(t *testing.T) {
			match, scope, err := resolver.FindTrustedByFileID(mime, "doc", tc.id)
			require.NoError(t, err)
			require.NotNil(t, match)
			require.Equal(t, tc.id, match.ID())
			require.Equal(t, tc.scope, scope)
		})
	}
	for _, id := range []string{"missing", team.ID(), "legacy", "other-identity", "pending-copy", trashed.ID(), "shared-with-me"} {
		t.Run(id, func(t *testing.T) {
			match, scope, err := resolver.FindTrustedByFileID(mime, "doc", id)
			require.NoError(t, err)
			require.Nil(t, match)
			require.Empty(t, scope)
		})
	}
	t.Run("wrong MIME", func(t *testing.T) {
		match, scope, err := resolver.FindTrustedByFileID("text/plain", "doc", personal.ID())
		require.NoError(t, err)
		require.Nil(t, match)
		require.Empty(t, scope)
	})
	t.Run("missing parent is not a miss", func(t *testing.T) {
		match, scope, err := resolver.FindTrustedByFileID(mime, "doc", "orphan")
		require.ErrorIs(t, err, vfs.ErrParentDoesNotExist)
		require.Nil(t, match)
		require.Empty(t, scope)
	})
}
