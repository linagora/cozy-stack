package lock

import (
	"sync"

	"github.com/cozy/cozy-stack/pkg/prefixer"
)

type InMemoryLockGetter struct {
	locks *sync.Map
}

func NewInMemory() *InMemoryLockGetter {
	return &InMemoryLockGetter{locks: new(sync.Map)}
}

func (i *InMemoryLockGetter) ReadWrite(db prefixer.Prefixer, name string) ErrorRWLocker {
	lock, _ := i.locks.LoadOrStore(db.DBPrefix()+"/"+name, &memLock{})

	return lock.(*memLock)
}

// LongOperation returns an in-memory lock, which does not expire.
func (i *InMemoryLockGetter) LongOperation(db prefixer.Prefixer, name string) ErrorLocker {
	return i.ReadWrite(db, name)
}

// IsInMemoryReadWrite reports whether the locker is process-local and has no lease expiry.
func IsInMemoryReadWrite(l ErrorRWLocker) bool {
	_, ok := l.(*memLock)
	return ok
}

type memLock struct {
	sync.RWMutex
}

func (ml *memLock) Lock() error  { ml.RWMutex.Lock(); return nil }
func (ml *memLock) RLock() error { ml.RWMutex.RLock(); return nil }
func (ml *memLock) Unlock()      { ml.RWMutex.Unlock() }
func (ml *memLock) RUnlock()     { ml.RWMutex.RUnlock() }
