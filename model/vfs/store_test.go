package vfs

import (
	"sync"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
)

// The hourly sweep of the store runs while requests write in it.
func TestMemStoreCleanRace(t *testing.T) {
	s := newMemStore().(*memStore)
	db := prefixer.NewPrefixer(0, "alice.cozycloud.local", "alice.cozycloud.local")

	var wg sync.WaitGroup
	deadline := time.Now().Add(300 * time.Millisecond)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for time.Now().Before(deadline) {
				key, _ := s.AddThumb(db, "img")
				_, _ = s.GetThumb(db, key)
				s.clean()
			}
		}()
	}
	wg.Wait()
}

// A secret of one kind must not be accepted as a secret of another kind.
func assertKindsApart(t *testing.T, store Store, db prefixer.Prefixer) {
	add := map[string]func() (string, error){
		"file":    func() (string, error) { return store.AddFile(db, FileIDPrefix+"some-id") },
		"thumb":   func() (string, error) { return store.AddThumb(db, "some-id") },
		"version": func() (string, error) { return store.AddVersion(db, "some-id/1-abc") },
		"archive": func() (string, error) { return store.AddArchive(db, &Archive{Name: "x", Files: []string{"/"}}) },
		"meta": func() (string, error) {
			return store.AddMetadata(db, &Metadata{"name": "x", "files": []interface{}{"/"}})
		},
	}
	get := map[string]func(string) error{
		"file":    func(k string) error { _, err := store.GetFile(db, k); return err },
		"thumb":   func(k string) error { _, err := store.GetThumb(db, k); return err },
		"version": func(k string) error { _, err := store.GetVersion(db, k); return err },
		"archive": func(k string) error { _, err := store.GetArchive(db, k); return err },
		"meta":    func(k string) error { _, err := store.GetMetadata(db, k); return err },
	}
	for added, addFn := range add {
		key, err := addFn()
		assert.NoError(t, err)
		for kind, getFn := range get {
			wantErr := ErrWrongToken
			if kind == "meta" {
				wantErr = ErrInvalidMetadataID
			}
			if kind == added {
				wantErr = nil
			}
			assert.Equal(t, wantErr, getFn(key), "%s secret read as %s", added, kind)
		}
	}
}

func TestStore(t *testing.T) {
	config.UseTestFile(t)

	t.Run("KindsApart", func(t *testing.T) {
		db := prefixer.NewPrefixer(0, "alice.cozycloud.local", "alice.cozycloud.local")
		assertKindsApart(t, newMemStore(), db)
		if testing.Short() {
			return
		}
		opt, err := redis.ParseURL("redis://localhost:6379/15")
		assert.NoError(t, err)
		assertKindsApart(t, newRedisStore(redis.NewClient(opt)), db)
	})

	t.Run("StoreInMemory", func(t *testing.T) {
		wasStoreTTL := storeTTL
		storeTTL = 100 * time.Millisecond
		defer func() { storeTTL = wasStoreTTL }()

		dbA := prefixer.NewPrefixer(0, "alice.cozycloud.local", "alice.cozycloud.local")
		dbB := prefixer.NewPrefixer(0, "bob.cozycloud.local", "bob.cozycloud.local")
		store := newMemStore()

		path := "/test/random/path.txt"
		key1, err := store.AddFile(dbA, path)
		assert.NoError(t, err)

		path2, err := store.GetFile(dbB, key1)
		assert.Equal(t, ErrWrongToken, err)
		assert.Zero(t, path2, "Inter-instances store leaking")

		path3, err := store.GetFile(dbA, key1)
		assert.NoError(t, err)
		assert.Equal(t, path, path3)

		time.Sleep(2 * storeTTL)

		path4, err := store.GetFile(dbA, key1)
		assert.Equal(t, ErrWrongToken, err)
		assert.Zero(t, path4, "no expiration")

		a := &Archive{
			Name: "test",
			Files: []string{
				"/archive/foo.jpg",
				"/archive/bar",
			},
		}
		key2, err := store.AddArchive(dbA, a)
		assert.NoError(t, err)

		a2, err := store.GetArchive(dbA, key2)
		assert.NoError(t, err)
		assert.Equal(t, a, a2)

		time.Sleep(2 * storeTTL)

		a3, err := store.GetArchive(dbA, key2)
		assert.Equal(t, ErrWrongToken, err)
		assert.Nil(t, a3, "no expiration")

		m := &Metadata{"foo": "bar"}
		key3, err := store.AddMetadata(dbA, m)
		assert.NoError(t, err)

		m2, err := store.GetMetadata(dbA, key3)
		assert.NoError(t, err)
		assert.Equal(t, m, m2)

		time.Sleep(2 * storeTTL)

		m3, err := store.GetArchive(dbA, key3)
		assert.Equal(t, ErrWrongToken, err)
		assert.Nil(t, m3, "no expiration")
	})

	t.Run("StoreInRedis", func(t *testing.T) {
		if testing.Short() {
			t.Skip("a redis is required for this test: test skipped due to the use of --short flag")
		}

		wasStoreTTL := storeTTL
		storeTTL = 100 * time.Millisecond
		defer func() { storeTTL = wasStoreTTL }()

		dbA := prefixer.NewPrefixer(0, "alice.cozycloud.local", "alice.cozycloud.local")
		dbB := prefixer.NewPrefixer(0, "bob.cozycloud.local", "bob.cozycloud.local")
		opt, err := redis.ParseURL("redis://localhost:6379/15")
		assert.NoError(t, err)
		cli := redis.NewClient(opt)
		store := newRedisStore(cli)

		path := "/test/random/path.txt"
		key1, err := store.AddFile(dbA, path)
		assert.NoError(t, err)

		path2, err := store.GetFile(dbB, key1)
		assert.Equal(t, ErrWrongToken, err)
		assert.Zero(t, path2, "Inter-instances store leaking")

		path3, err := store.GetFile(dbA, key1)
		assert.NoError(t, err)
		assert.Equal(t, path, path3)

		time.Sleep(2 * storeTTL)

		path4, err := store.GetFile(dbA, key1)
		assert.Equal(t, ErrWrongToken, err)
		assert.Zero(t, path4, "no expiration")

		a := &Archive{
			Name: "test",
			Files: []string{
				"/archive/foo.jpg",
				"/archive/bar",
			},
		}
		key2, err := store.AddArchive(dbA, a)
		assert.NoError(t, err)

		a2, err := store.GetArchive(dbA, key2)
		assert.NoError(t, err)
		assert.Equal(t, a, a2)

		time.Sleep(2 * storeTTL)

		a3, err := store.GetArchive(dbA, key2)
		assert.Equal(t, ErrWrongToken, err)
		assert.Nil(t, a3, "no expiration")

		m := &Metadata{"foo": "bar"}
		key3, err := store.AddMetadata(dbA, m)
		assert.NoError(t, err)

		m2, err := store.GetMetadata(dbA, key3)
		assert.NoError(t, err)
		assert.Equal(t, m, m2)

		time.Sleep(2 * storeTTL)

		m3, err := store.GetArchive(dbA, key3)
		assert.Equal(t, ErrWrongToken, err)
		assert.Nil(t, m3, "no expiration")
	})
}
