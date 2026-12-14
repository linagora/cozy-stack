package logger

import (
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLogger_RedisDebugger(t *testing.T) {
	if testing.Short() {
		t.Skip("a redis is required for this test: test skipped due to the use of --short flag")
	}

	opt, err := redis.ParseURL("redis://localhost:6379/0")
	require.NoError(t, err)

	t.Run("Success simple instance", func(t *testing.T) {
		dbg, err := NewRedisDebugger(redis.NewClient(opt))
		require.NoError(t, err)
		defer dbg.Close()

		domain := createValidName(t)

		err = dbg.AddDomain(domain, time.Second)
		require.NoError(t, err)

		// The domain comes back through Redis
		assert.Eventually(t, func() bool { return dbg.ExpiresAt(domain) != nil },
			5*time.Second, 10*time.Millisecond)
	})

	t.Run("a new domain is propagated across instances", func(t *testing.T) {
		dbg1, err := NewRedisDebugger(redis.NewClient(opt))
		require.NoError(t, err)
		defer dbg1.Close()

		dbg2, err := NewRedisDebugger(redis.NewClient(opt))
		require.NoError(t, err)
		defer dbg2.Close()

		domain := createValidName(t)

		// The instance "dbg1" add the domain "foo", for longer than the test
		// so that only the removal can make it go away
		err = dbg1.AddDomain(domain, time.Minute)
		require.NoError(t, err)

		// The instance "dbg2" also have the expiration
		assert.Eventually(t, func() bool { return dbg2.ExpiresAt(domain) != nil },
			5*time.Second, 10*time.Millisecond)

		// Delete the key with "dbg2"
		dbg2.RemoveDomain(domain)

		// The key doesn't exist for "dbg1" anymore
		assert.Eventually(t, func() bool { return dbg1.ExpiresAt(domain) == nil },
			5*time.Second, 10*time.Millisecond)
	})

	t.Run("Invalid domain name format", func(t *testing.T) {
		dbg, err := NewRedisDebugger(redis.NewClient(opt))
		require.NoError(t, err)

		err = dbg.AddDomain("foo/bar", time.Second)
		assert.ErrorIs(t, err, ErrInvalidDomainFormat)
	})
}

func createValidName(t *testing.T) string {
	return strings.ReplaceAll(t.Name(), "/", "_")
}
