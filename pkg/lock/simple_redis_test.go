package lock

import (
	"context"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// redisLockTester gives the locks that several cozy-stacks would have for the
// same name: each stack has its own getter, and thus its own local state.
type redisLockTester struct {
	t      *testing.T
	client *redis.Client
	name   string
	key    string
}

func newRedisLockTester(t *testing.T, name string) *redisLockTester {
	t.Helper()
	if testing.Short() {
		t.Skip("a redis is required for this test: test skipped due to the use of --short flag")
	}

	opt, err := redis.ParseURL(redisTestURL())
	require.NoError(t, err)
	client := redis.NewClient(opt)
	key := basicLockNS + "cozy.local/" + name
	require.NoError(t, client.Del(context.Background(), key).Err())
	t.Cleanup(func() {
		_ = client.Del(context.Background(), key).Err()
		_ = client.Close()
	})

	return &redisLockTester{t: t, client: client, name: name, key: key}
}

// stack returns the lock of a new cozy-stack. The timeout is both the lease
// of the lock and the maximal time to wait for it.
func (rt *redisLockTester) stack(timeout time.Duration) *redisLock {
	db := prefixer.NewPrefixer(0, "cozy.local", "cozy.local")
	l := NewRedisLockGetter(rt.client).ReadWrite(db, rt.name).(*redisLock)
	require.Equal(rt.t, rt.key, l.key)
	l.timeout = timeout
	l.waitRetry = 10 * time.Millisecond
	return l
}

func (rt *redisLockTester) exists() bool {
	n, err := rt.client.Exists(context.Background(), rt.key).Result()
	require.NoError(rt.t, err)
	return n > 0
}

func TestRedisLockRetriesSoonerAtFirst(t *testing.T) {
	rt := newRedisLockTester(t, "test-first-retries")
	holder := rt.stack(5 * time.Second)
	waiter := rt.stack(5 * time.Second)
	waiter.waitRetry = 400 * time.Millisecond

	require.NoError(t, holder.Lock())
	go func() {
		time.Sleep(30 * time.Millisecond)
		holder.Unlock()
	}()

	// The lock is released after 30ms: there is no need to wait for a whole
	// waitRetry before trying again
	start := time.Now()
	require.NoError(t, waiter.Lock())
	assert.Less(t, time.Since(start), waiter.waitRetry*3/4)
	waiter.Unlock()
	require.False(t, rt.exists())
}
