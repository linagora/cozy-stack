package sharing

import (
	"context"
	"testing"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUploadStoreIsShared(t *testing.T) {
	if (&memStore{}).IsShared() {
		t.Fatal("memory upload store must not be shared")
	}
	if !(&redisStore{}).IsShared() {
		t.Fatal("redis upload store must be shared")
	}
}

// The upload store shares its Redis database with the vfs store: a key from
// the request must not reach the secrets of the vfs store.
func TestRedisUploadStoreKeepsToItsKeys(t *testing.T) {
	if testing.Short() {
		t.Skip("a redis is required for this test: test skipped due to the use of --short flag")
	}
	opt, err := redis.ParseURL("redis://localhost:6379/15")
	require.NoError(t, err)
	ctx := context.Background()
	cli := redis.NewClient(opt)
	store := &redisStore{cli, ctx}
	db := prefixer.NewPrefixer(0, "alice.cozycloud.local", "alice.cozycloud.local")

	key, err := store.Save(db, &FileDocWithRevisions{FileDoc: &vfs.FileDoc{DocName: "foo"}})
	require.NoError(t, err)
	doc, err := store.Get(db, key)
	require.NoError(t, err)
	require.NotNil(t, doc)
	assert.Equal(t, "foo", doc.DocName)

	// What the vfs store writes for upload metadata
	require.NoError(t, cli.Set(ctx, db.DBPrefix()+":meta:abcd", `{"name":"bar"}`, uploadStoreTTL).Err())
	doc, err = store.Get(db, "meta:abcd")
	assert.NoError(t, err)
	assert.Nil(t, doc)
}
