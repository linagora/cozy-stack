package lock

import (
	"context"
	"errors"
	"math/rand"
	"runtime"
	"sync"
	"time"
	"weak"

	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/cozy/cozy-stack/pkg/utils"
	"github.com/redis/go-redis/v9"
)

// A lock is a single redis key, and its type tells how the lock is held:
//
//   - a string when the lock is held for writing. Its value is the token of
//     the writer, and it expires with the lease of the writer.
//   - a sorted set when the lock is held for reading. There is one member per
//     reader, whatever the cozy-stack it comes from: the member is the token
//     of the reader and its score is the time when its lease expires (in
//     milliseconds, with the clock of redis). A reader that does not release
//     its lease, after a crash for example, is thus forgotten when its own
//     lease expires, and not when the leases of the other readers do. The key
//     expires with the last lease.
//
// The sorted set can also have the writerWaiting member, with the same
// meaning for its score. It is added by a writer that waits for the readers
// to release the lock, and no new reader is accepted while it is there.
// Without it, readers that overlap would keep the lock forever.
//
// Using a single key means that the scripts work with a redis cluster, and
// that a cozy-stack with the previous format (a string for both readers and
// writers, taken with SETNX) is still excluded by a lock taken with this one,
// and the other way round, which matters when several versions of the stack
// run at the same time during a deployment.
//
// The scripts for the readers read the clock of redis and then write, which
// requires the replication of the effects of the scripts, i.e. redis >= 5.

// writerWaiting cannot be the token of a reader: "!" is not in the alphabet
// of the tokens.
const writerWaiting = "!writer"

// luaLock takes the lock for writing if it is free. When it is held by
// readers, it tells them that a writer is waiting. A lock that is never taken
// for reading only needs SET here, and TYPE when it is already held.
//
// ARGV: token, lease (ms), writerWaiting, lifetime of writerWaiting (ms), and
// "0" when the caller cannot take the lock for now and only wants to tell the
// readers that it is waiting.
const luaLock = `
if ARGV[5] == "1" and redis.call("set", KEYS[1], ARGV[1], "nx", "px", ARGV[2]) then return 1 end
if redis.call("type", KEYS[1]).ok ~= "zset" then return 0 end
local time = redis.call("time")
local now = time[1] * 1000 + math.floor(time[2] / 1000)
redis.call("zremrangebyscore", KEYS[1], "-inf", now)
local readers = redis.call("zcard", KEYS[1])
if redis.call("zscore", KEYS[1], ARGV[3]) then readers = readers - 1 end
if readers > 0 then
  redis.call("zadd", KEYS[1], now + ARGV[4], ARGV[3])
  local last = redis.call("zrange", KEYS[1], -1, -1, "withscores")
  redis.call("pexpireat", KEYS[1], last[2])
  return 0
end
if ARGV[5] ~= "1" then return 0 end
redis.call("set", KEYS[1], ARGV[1], "px", ARGV[2])
return 1
`

// luaRLock takes the lock for reading, except if it is held by a writer, or
// if a writer is waiting for it.
//
// ARGV: token, lease (ms), writerWaiting.
const luaRLock = `
local kind = redis.call("type", KEYS[1]).ok
if kind == "string" then return 0 end
local time = redis.call("time")
local now = time[1] * 1000 + math.floor(time[2] / 1000)
if kind == "zset" then
  redis.call("zremrangebyscore", KEYS[1], "-inf", now)
  if redis.call("zscore", KEYS[1], ARGV[3]) then return 0 end
end
redis.call("zadd", KEYS[1], now + ARGV[2], ARGV[1])
local last = redis.call("zrange", KEYS[1], -1, -1, "withscores")
redis.call("pexpireat", KEYS[1], last[2])
return 1
`

// luaRUnlock releases the lease of a reader. Redis removes the key with its
// last member.
//
// ARGV: token.
const luaRUnlock = `
if redis.call("type", KEYS[1]).ok ~= "zset" then return 0 end
local removed = redis.call("zrem", KEYS[1], ARGV[1])
local last = redis.call("zrange", KEYS[1], -1, -1, "withscores")
if last[2] then redis.call("pexpireat", KEYS[1], last[2]) end
return removed
`

// luaRefresh and luaRelease extend and release the lease of a writer. The
// type is checked as readers may have taken the lock after the lease of the
// writer has expired, and GET fails on a sorted set.
//
// ARGV: token, and the lease (ms) for luaRefresh.
const luaRefresh = `if redis.call("type", KEYS[1]).ok == "string" and redis.call("get", KEYS[1]) == ARGV[1] then return redis.call("pexpire", KEYS[1], ARGV[2]) else return 0 end`
const luaRelease = `if redis.call("type", KEYS[1]).ok == "string" and redis.call("get", KEYS[1]) == ARGV[1] then return redis.call("del", KEYS[1]) else return 0 end`

type subRedisInterface interface {
	Eval(ctx context.Context, script string, keys []string, args ...interface{}) *redis.Cmd
}

const (
	basicLockNS = "locks:"

	// LockValueSize is the size of the random value used to ensure a lock
	// is ours. If two stack were to generate the same value, locks will break.
	lockTokenSize = 20

	// LockTimeout is the expiration of a redis lock if any operation is longer
	// than this, it should refresh the lock.
	LockTimeout = 20 * time.Second

	// WaitTimeout is the maximum time to wait before returning control to caller.
	WaitTimeout = 1 * time.Minute

	// WaitRetry is the maximal time to wait between retries.
	WaitRetry = 100 * time.Millisecond

	// firstRetryDivisor gives the time to wait before the first retry, as a
	// fraction of WaitRetry.
	firstRetryDivisor = 16

	// writerWaitingRetries is the number of retries of a waiting writer that
	// the readers wait for, before considering that the writer has given up.
	writerWaitingRetries = 3
)

var (
	// ErrTooManyRetries is the error returned when despite several tries
	// we never managed to get a lock
	ErrTooManyRetries = errors.New("abort after too many failures without getting the lock")
)

var redislocksMu sync.Mutex
var redisRng = rand.New(rand.NewSource(time.Now().UnixNano()))
var redisLogger = logger.WithNamespace("redis-lock")

func newLockToken() string {
	redislocksMu.Lock()
	defer redislocksMu.Unlock()
	return utils.RandomStringFast(redisRng, lockTokenSize)
}

type RedisLockGetter struct {
	client redis.UniversalClient
	mu     sync.Mutex
	// locks are weak pointers: a lock is shared while a goroutine of this
	// cozy-stack holds it, and its entry goes away once none does, as a stack
	// makes locks for many names (one per file for the thumbnails).
	locks map[string]weak.Pointer[redisLock]
}

func NewRedisLockGetter(client redis.UniversalClient) *RedisLockGetter {
	return &RedisLockGetter{
		client: client,
		locks:  make(map[string]weak.Pointer[redisLock]),
	}
}

func (r *RedisLockGetter) ReadWrite(db prefixer.Prefixer, name string) ErrorRWLocker {
	ns := db.DBPrefix() + "/" + name
	r.mu.Lock()
	defer r.mu.Unlock()
	if lock := r.locks[ns].Value(); lock != nil {
		return lock
	}
	lock := &redisLock{
		client:    r.client,
		ctx:       context.Background(),
		timeout:   LockTimeout,
		waitRetry: WaitRetry,
		key:       basicLockNS + ns,
	}
	r.locks[ns] = weak.Make(lock)
	runtime.AddCleanup(lock, r.forget, ns)
	return lock
}

// forget removes the entry of a lock that no goroutine holds anymore, unless
// a new lock was made for the same name since.
func (r *RedisLockGetter) forget(ns string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.locks[ns].Value() == nil {
		delete(r.locks, ns)
	}
}

// LongOperation returns a lock suitable for long operations. It will refresh
// the lock in redis to avoid its automatic expiration.
func (r *RedisLockGetter) LongOperation(db prefixer.Prefixer, name string) ErrorLocker {
	return &longOperation{
		lock:    r.ReadWrite(db, name).(*redisLock),
		timeout: LockTimeout,
	}
}

// redisLock is shared by the goroutines of this cozy-stack that use the same
// lock. Redis is what excludes the other cozy-stacks. The fields below mu are
// only there to know what to release, as Unlock and RUnlock have no
// arguments, and to keep the goroutines of this cozy-stack excluded from each
// other when a lease has expired in redis before being released.
type redisLock struct {
	client    subRedisInterface
	ctx       context.Context
	timeout   time.Duration
	waitRetry time.Duration
	key       string

	mu sync.Mutex
	// writing is true when the lock is held for writing by this cozy-stack.
	writing bool
	// token is the token of the writer when writing is true.
	token string
	// readTokens are the tokens of the readers of this cozy-stack, the oldest
	// first.
	readTokens []string
}

func (rl *redisLock) Lock() error {
	token := newLockToken()
	return rl.retry(func() (bool, error) { return rl.obtainsWriting(token) })
}

// retry calls obtains until it gives the lock, or the timeout of the lock.
func (rl *redisLock) retry(obtains func() (bool, error)) error {
	// Calculate the timestamp we are willing to wait for.
	stop := time.Now().Add(rl.timeout)

	// Most locks are held for a few milliseconds: the first retries are
	// close, and the next ones are spaced out up to waitRetry.
	wait := rl.waitRetry / firstRetryDivisor
	for {
		ok, err := obtains()
		if err != nil || ok {
			return err
		}
		if time.Now().Add(wait).After(stop) {
			return ErrTooManyRetries
		}
		time.Sleep(wait)
		wait = min(2*wait, rl.waitRetry)
	}
}

func (rl *redisLock) Extend() error {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	ok, err := rl.extends()
	if err != nil {
		return err
	}
	if !ok {
		return errLockLost
	}
	return nil
}

func (rl *redisLock) RLock() error {
	token := newLockToken()
	return rl.retry(func() (bool, error) { return rl.obtainsReading(token) })
}

func (rl *redisLock) obtainsWriting(token string) (bool, error) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if rl.writing {
		return false, nil
	}

	// The readers of this cozy-stack must have released the lock, even if
	// redis has forgotten them. In the meantime, the script still tells the
	// readers of every cozy-stack that a writer is waiting.
	canObtain := "1"
	if len(rl.readTokens) > 0 {
		canObtain = "0"
	}
	waiting := writerWaitingRetries * rl.waitRetry
	ok, err := rl.run(luaLock, token, rl.timeout.Milliseconds(),
		writerWaiting, waiting.Milliseconds(), canObtain)
	if err != nil || !ok {
		return false, err
	}

	rl.writing = true
	rl.token = token
	return true, nil
}

func (rl *redisLock) obtainsReading(token string) (bool, error) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if rl.writing {
		return false, nil
	}

	ok, err := rl.run(luaRLock, token, rl.timeout.Milliseconds(), writerWaiting)
	if err != nil || !ok {
		return false, err
	}

	rl.readTokens = append(rl.readTokens, token)
	return true, nil
}

func (rl *redisLock) extends() (bool, error) {
	if !rl.writing {
		return false, nil
	}

	// we already have a lock, attempts to extends it
	return rl.run(luaRefresh, rl.token, LockTimeout.Milliseconds())
}

func (rl *redisLock) Unlock() {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	if len(rl.readTokens) > 0 {
		redisLogger.Errorf("Invalid unlocking: true %d (%s)", len(rl.readTokens), rl.key)
		return
	}
	if !rl.writing {
		return
	}

	if _, err := rl.run(luaRelease, rl.token); err != nil {
		redisLogger.Warnf("Failed to unlock: %s (%s)", err.Error(), rl.key)
	}

	rl.writing = false
	rl.token = ""
}

func (rl *redisLock) RUnlock() {
	token, ok := rl.popReadToken()
	if !ok {
		return
	}
	// Redis is called without mu, to not make the other readers of this
	// cozy-stack wait. Until then, redis still refuses the writers.
	if _, err := rl.run(luaRUnlock, token); err != nil {
		redisLogger.Warnf("Failed to unlock: %s (%s)", err.Error(), rl.key)
	}
}

func (rl *redisLock) popReadToken() (string, bool) {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	if rl.writing {
		redisLogger.Errorf("Invalid unlocking: false -1 (%s)", rl.key)
		return "", false
	}
	if len(rl.readTokens) == 0 {
		return "", false
	}

	// The readers cannot be told apart, so the oldest lease is released: the
	// readers that remain are covered by the leases that expire the latest.
	token := rl.readTokens[0]
	rl.readTokens = rl.readTokens[1:]
	if len(rl.readTokens) == 0 {
		rl.readTokens = nil
	}
	return token, true
}

// run executes a script on the key of the lock, and returns true if the
// script has changed something.
func (rl *redisLock) run(script string, args ...interface{}) (bool, error) {
	ret, err := rl.client.Eval(rl.ctx, script, []string{rl.key}, args...).Int64()
	if err != nil {
		return false, err // most probably redis connectivity error
	}
	return ret == 1, nil
}
