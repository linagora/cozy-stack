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

func TestRedisLockSharesReadersBetweenStacks(t *testing.T) {
	rt := newRedisLockTester(t, "test-shared-readers")
	a := rt.stack(5 * time.Second)
	b := rt.stack(5 * time.Second)
	c := rt.stack(5 * time.Second)
	// This stack does not wait for long when the lock is not available
	other := rt.stack(100 * time.Millisecond)

	// Two stacks can read at the same time
	require.NoError(t, a.RLock())
	require.NoError(t, b.RLock())
	require.NoError(t, b.RLock())
	b.RUnlock()

	// And they exclude the writer of another stack, until the last reader
	// has released the lock
	require.Equal(t, ErrTooManyRetries, other.Lock())
	a.RUnlock()
	require.Equal(t, ErrTooManyRetries, other.Lock())
	b.RUnlock()
	require.NoError(t, c.Lock())

	// A writer excludes the readers and the writers of the other stacks
	require.Equal(t, ErrTooManyRetries, other.RLock())
	require.Equal(t, ErrTooManyRetries, other.Lock())
	c.Unlock()
	require.NoError(t, a.RLock())
	a.RUnlock()

	// Nothing is left in redis
	require.False(t, rt.exists())
}

func TestRedisLockWriterIsNotStarvedByReaders(t *testing.T) {
	rt := newRedisLockTester(t, "test-writer-waiting")
	ctx := context.Background()
	a := rt.stack(5 * time.Second)
	b := rt.stack(100 * time.Millisecond)
	c := rt.stack(5 * time.Second)

	require.NoError(t, a.RLock())

	locked := make(chan error)
	go func() { locked <- c.Lock() }()
	require.Eventually(t, func() bool {
		return rt.client.ZScore(ctx, rt.key, writerWaiting).Err() == nil
	}, time.Second, 5*time.Millisecond, "the writer has not told that it is waiting")

	// The lock is only held by a reader, but a new reader would delay the
	// writer that is waiting
	require.Equal(t, ErrTooManyRetries, b.RLock())
	select {
	case err := <-locked:
		t.Fatalf("the lock has been taken for writing with a reader: %v", err)
	default:
	}

	a.RUnlock()
	require.NoError(t, <-locked)
	require.Equal(t, ErrTooManyRetries, b.RLock())
	c.Unlock()

	require.NoError(t, b.RLock())
	b.RUnlock()
	require.False(t, rt.exists())
}

func TestRedisLockForgetsWriterThatGaveUp(t *testing.T) {
	rt := newRedisLockTester(t, "test-writer-gave-up")
	a := rt.stack(5 * time.Second)
	b := rt.stack(5 * time.Second)
	c := rt.stack(100 * time.Millisecond)

	require.NoError(t, a.RLock())
	require.Equal(t, ErrTooManyRetries, c.Lock())

	// The writer no longer waits: the readers are accepted again, way before
	// the end of the lease of the first reader.
	start := time.Now()
	require.NoError(t, b.RLock())
	assert.Less(t, time.Since(start), time.Second)

	b.RUnlock()
	a.RUnlock()
	require.False(t, rt.exists())
}

func TestRedisLockForgetsReaderAfterItsLease(t *testing.T) {
	rt := newRedisLockTester(t, "test-lost-reader")
	lease := time.Second
	lost := rt.stack(lease)
	reader := rt.stack(lease)
	writer := rt.stack(100 * time.Millisecond)

	// A reader that never releases the lock, like a stack that has crashed
	start := time.Now()
	require.NoError(t, lost.RLock())

	time.Sleep(600 * time.Millisecond)
	require.NoError(t, reader.RLock())

	// The lease of the lost reader has expired, not the lease of the other
	// reader
	time.Sleep(start.Add(lease + 200*time.Millisecond).Sub(time.Now()))
	require.Equal(t, ErrTooManyRetries, writer.Lock())

	reader.RUnlock()
	require.NoError(t, writer.Lock())
	writer.Unlock()
	require.False(t, rt.exists())
}

func TestRedisLockWithStackOfPreviousVersion(t *testing.T) {
	rt := newRedisLockTester(t, "test-previous-format")
	ctx := context.Background()
	l := rt.stack(100 * time.Millisecond)

	// The previous versions take the lock with SETNX, for reading and writing
	legacy := func() bool {
		ok, err := rt.client.SetNX(ctx, rt.key, "legacy-token", time.Minute).Result()
		require.NoError(t, err)
		return ok
	}

	require.True(t, legacy())
	require.Equal(t, ErrTooManyRetries, l.RLock())
	require.Equal(t, ErrTooManyRetries, l.Lock())
	require.NoError(t, rt.client.Del(ctx, rt.key).Err())

	require.NoError(t, l.RLock())
	require.False(t, legacy())
	l.RUnlock()

	require.NoError(t, l.Lock())
	require.False(t, legacy())
	l.Unlock()

	require.True(t, legacy())
}

func TestRedisLockHammerSeveralStacks(t *testing.T) {
	rt := newRedisLockTester(t, "test-hammer-stacks")

	const (
		nbStacks  = 3
		nbReaders = 4
	)
	// Number of active readers + 10000 * number of active writers.
	var activity int32
	cdone := make(chan bool)
	for i := 0; i < nbStacks; i++ {
		l := rt.stack(30 * time.Second)
		go writer(l, nb, &activity, cdone)
		for j := 0; j < nbReaders; j++ {
			go reader(l, nb, &activity, cdone)
		}
	}
	for i := 0; i < nbStacks*(1+nbReaders); i++ {
		<-cdone
	}

	require.False(t, rt.exists())
}
