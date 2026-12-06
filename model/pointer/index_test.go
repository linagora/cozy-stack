package pointer

import (
	"os"
	"testing"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	os.Exit(testutils.RunTestMainWithCouchDB(m))
}
func TestReadAfterTheInstanceIsRecreated(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())

	t.Run("DestroyedInThisProcess", func(t *testing.T) {
		inst := setup.GetTestInstance()
		_, err := List(inst)
		require.NoError(t, err)
		require.NoError(t, lifecycle.Destroy(inst.Domain))
		_, cached := indexedDBs.Load(inst.DBPrefix())
		assert.False(t, cached)
		again := setup.GetTestInstance()
		require.Equal(t, inst.DBPrefix(), again.DBPrefix())
		_, err = List(again)
		require.NoError(t, err)
		_, err = FindByExternalID(again, "doc-1")
		require.NoError(t, err)
	})

	t.Run("DestroyedByAnotherProcess", func(t *testing.T) {
		inst := setup.GetTestInstance()
		indexedDBs.Store(inst.DBPrefix(), struct{}{})
		_, err := List(inst)
		require.NoError(t, err)
	})

	t.Run("StaleCacheBeforeAnyFile", func(t *testing.T) {
		owner := setup.GetTestInstance()
		// Start with a genuinely absent files database, not one whose shards
		// CouchDB may still be removing after DeleteDB has returned.
		inst := &instance.Instance{Domain: owner.Domain, Prefix: owner.DBPrefix() + "-before-any-file", CouchCluster: owner.CouchCluster}
		_, err := couchdb.DBStatus(inst, consts.Files)
		require.True(t, couchdb.IsNoDatabaseError(err), "unexpected initial database state: %v", err)
		t.Cleanup(func() {
			indexedDBs.Delete(inst.DBPrefix())
			assert.NoError(t, couchdb.DeleteDB(inst, consts.Files))
		})
		indexedDBs.Store(inst.DBPrefix(), struct{}{})
		files, err := List(inst)
		require.NoError(t, err)
		assert.Empty(t, files)
		_, err = couchdb.DBStatus(inst, consts.Files)
		require.NoError(t, err)
	})
}
