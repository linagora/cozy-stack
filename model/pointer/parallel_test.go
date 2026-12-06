package pointer

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/couchdb/mango"
	"github.com/cozy/cozy-stack/pkg/lock"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/cozy/cozy-stack/tests/testutils"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestByInstance(t *testing.T) {
	groups := byInstance([]Item{{Instance: "a"}, {Instance: "b"}, {Instance: " A "}, {Instance: "c"}, {Instance: "b"},
		{Instance: "xn--bcher-kva.example"}, {Instance: "bücher.example"}}, normalizedDomain, 4)
	require.Len(t, groups, 4)
	assert.Equal(t, []string{"a", " A "}, []string{groups[0][0].Instance, groups[0][1].Instance})
	assert.Len(t, groups[1], 2)
	assert.Len(t, groups[2], 1)
	assert.Len(t, groups[3], 2, "the punycode and the unicode of a domain are one instance")
}

func TestParallelBatch(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	config.GetConfig().RabbitMQ.Exchanges = []config.RabbitExchange{{Queues: []config.RabbitQueue{{Name: Queue, Workers: 8}}}}
	insts := make([]*instance.Instance, 3)
	for i := range insts {
		insts[i] = testutils.NewSetup(t, fmt.Sprintf("%s_%d", t.Name(), i)).GetTestInstance()
	}
	ctx := context.Background()
	h := NewHandler(nil)
	t0 := time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC)
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Docs"}
	delivery := func(items ...Item) amqp.Delivery {
		return amqp.Delivery{RoutingKey: RoutingKeyBatch, Body: mustJSON(t, Batch{App: b.App, Mime: b.Mime, Folder: b.Folder, Items: items})}
	}
	pointersOf := func(inst *instance.Instance, externalID string) []*vfs.FileDoc {
		t.Helper()
		files, err := findPointers(inst, mango.Equal("metadata.externalId", externalID), 10)
		require.NoError(t, err)
		return files
	}

	t.Run("TheItemsOfAnInstanceKeepTheirOrder", func(t *testing.T) {
		// Same document, same asOf: only the order of the batch tells which
		// name wins, on every instance
		var items []Item
		for _, inst := range insts {
			for n := range 10 {
				items = append(items, Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "ordered", Name: fmt.Sprintf("N-%d.docs-note", n), AsOf: t0})
			}
		}
		require.NoError(t, h.Handle(ctx, delivery(items...)))
		for _, inst := range insts {
			files := pointersOf(inst, "ordered")
			require.Len(t, files, 1)
			assert.Equal(t, "N-9.docs-note", files[0].DocName)
		}
	})

	// meet holds every item that asks for the lock of its instance until k of
	// them ask at once, or 3 s went by, and tells how many asked at once at
	// most. The lock alone keeps two items of an instance from running at once
	// but not in order; only the batch makes the second one wait for the first
	// before it asks.
	meet := func(t *testing.T, k int, on ...*instance.Instance) *int {
		realLock := pointerLock
		t.Cleanup(func() { pointerLock = realLock })
		watched := map[string]bool{}
		for _, inst := range on {
			watched[inst.DBPrefix()] = true
		}
		var mu sync.Mutex
		var open sync.Once
		inFlight, most := 0, 0
		all := make(chan struct{})
		pointerLock = func(inst *instance.Instance) lock.ErrorRWLocker {
			l := realLock(inst)
			if !watched[inst.DBPrefix()] {
				return l
			}
			return &gatedLock{ErrorRWLocker: l, enter: func() {
				mu.Lock()
				inFlight++
				most = max(most, inFlight)
				if inFlight == k {
					open.Do(func() { close(all) })
				}
				mu.Unlock()
				select {
				case <-all:
				case <-time.After(3 * time.Second):
				}
			}, leave: func() {
				mu.Lock()
				inFlight--
				mu.Unlock()
			}}
		}
		return &most
	}

	t.Run("TheItemsOfAnInstanceNeverRunAtOnce", func(t *testing.T) {
		inst := insts[1]
		most := meet(t, 2, inst)
		require.NoError(t, h.Handle(ctx, delivery(
			Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "apart-1", Name: "A1.docs-note", AsOf: t0},
			Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "apart-2", Name: "A2.docs-note", AsOf: t0},
		)))
		assert.Equal(t, 1, *most)
	})

	t.Run("TheInstancesRunAtOnce", func(t *testing.T) {
		most := meet(t, len(insts), insts...)
		var items []Item
		for _, inst := range insts {
			items = append(items, Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "together", Name: "T.docs-note", AsOf: t0})
		}
		require.NoError(t, h.Handle(ctx, delivery(items...)))
		assert.Equal(t, len(insts), *most)
	})

	t.Run("NoMoreInstancesThanWorkersAtOnce", func(t *testing.T) {
		config.GetConfig().RabbitMQ.Exchanges[0].Queues[0].Workers = 2
		t.Cleanup(func() { config.GetConfig().RabbitMQ.Exchanges[0].Queues[0].Workers = 8 })
		most := meet(t, len(insts), insts...)
		var items []Item
		for _, inst := range insts {
			items = append(items, Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "bounded", Name: "B.docs-note", AsOf: t0})
		}
		require.NoError(t, h.Handle(ctx, delivery(items...)))
		assert.Equal(t, 2, *most)
	})

	t.Run("TheAsOfGuardHoldsUnderConcurrency", func(t *testing.T) {
		// The same pointer from several batches at once, in any order: the
		// latest asOf wins and there is one file
		inst := insts[0]
		const n = 16
		start := make(chan struct{})
		var wg sync.WaitGroup
		for _, k := range rand.Perm(n) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, err := Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "raced", Name: fmt.Sprintf("R-%d.docs-note", k), AsOf: t0.Add(time.Duration(k) * time.Second)})
				assert.NoError(t, err)
			}()
		}
		close(start)
		wg.Wait()
		files := pointersOf(inst, "raced")
		require.Len(t, files, 1)
		assert.Equal(t, fmt.Sprintf("R-%d.docs-note", n-1), files[0].DocName)
		assert.Equal(t, t0.Add((n-1)*time.Second).Format(time.RFC3339Nano), files[0].Metadata[ExternalAsOfKey])
	})

	t.Run("AConflictIsTransientAndTheRedeliveryConverges", func(t *testing.T) {
		inst := insts[1]
		first := Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "conflicted", Name: "C.docs-note", Role: "reader", AsOf: t0}
		_, err := Apply(b, &first)
		require.NoError(t, err)
		stale := pointersOf(inst, "conflicted")[0]
		// A person writes the file between the read and the write of an item
		other := stale.Clone().(*vfs.FileDoc)
		other.Tags = []string{"mine"}
		require.NoError(t, inst.VFS().UpdateFileDoc(stale, other))

		second := Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "conflicted", Name: "C.docs-note", Role: "writer", AsOf: t0.Add(time.Second)}
		_, err = Ensure(inst, b, &second, stale)
		require.Error(t, err)
		assert.True(t, couchdb.IsConflictError(err), "%s", err)
		assert.NotErrorIs(t, permanentOrNot(err), errDefinitive, "a redelivery may fix it")

		require.NoError(t, h.Handle(ctx, delivery(second)))
		file := pointersOf(inst, "conflicted")[0]
		assert.Equal(t, "writer", file.Metadata[ExternalRoleKey])
		assert.Equal(t, []string{"mine"}, file.Tags)
	})

	t.Run("AFailingInstanceDoesNotStopTheOthers", func(t *testing.T) {
		failing := insts[2]
		realDefine := defineIndex
		t.Cleanup(func() { defineIndex = realDefine })
		for _, mode := range []string{"error", "panic"} {
			t.Run(mode, func(t *testing.T) {
				ext := "failing-" + mode
				defineIndex = func(db prefixer.Prefixer, index *mango.Index) error {
					if db.DBPrefix() == failing.DBPrefix() {
						if mode == "panic" {
							panic("boom")
						}
						return errors.New("couchdb is away")
					}
					return realDefine(db, index)
				}
				indexedDBs.Delete(failing.DBPrefix())
				items := []Item{{Op: OpEnsure, Instance: failing.Domain, ExternalID: ext, Name: ext + ".docs-note", AsOf: t0}}
				for _, inst := range insts[:2] {
					items = append(items, Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: ext, Name: ext + ".docs-note", AsOf: t0})
				}
				err := h.Handle(ctx, delivery(items...))
				require.Error(t, err, "the batch is sent back to the queue")
				for _, inst := range insts[:2] {
					assert.Len(t, pointersOf(inst, ext), 1)
				}

				defineIndex = realDefine
				require.NoError(t, h.Handle(ctx, delivery(items...)), "the redelivery")
				for _, inst := range insts {
					assert.Len(t, pointersOf(inst, ext), 1)
				}
			})
		}
	})

	t.Run("AFailedItemDoesNotStopTheNextOnesOfItsInstance", func(t *testing.T) {
		inst := insts[2]
		realDefine := defineIndex
		t.Cleanup(func() { defineIndex = realDefine })
		var once sync.Once
		defineIndex = func(db prefixer.Prefixer, index *mango.Index) error {
			first := false
			once.Do(func() { first = true })
			if first {
				return errors.New("couchdb is away")
			}
			return realDefine(db, index)
		}
		indexedDBs.Delete(inst.DBPrefix())
		err := h.Handle(ctx, delivery(
			Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "next-1", Name: "N1.docs-note", AsOf: t0},
			Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "next-2", Name: "N2.docs-note", AsOf: t0},
		))
		require.Error(t, err, "the batch is sent back to the queue")
		assert.Empty(t, pointersOf(inst, "next-1"))
		assert.Len(t, pointersOf(inst, "next-2"), 1, "the item after a failed one is applied")
	})

	t.Run("AnAliasIsTheSameInstance", func(t *testing.T) {
		inst := insts[0]
		alias := "alias" + inst.Domain
		inst.DomainAliases = append(inst.DomainAliases, alias)
		require.NoError(t, instance.Update(inst))
		groups := byInstance([]Item{{Instance: inst.Domain}, {Instance: insts[1].Domain}, {Instance: alias}}, instanceDomain, 4)
		require.Len(t, groups, 2)
		assert.Len(t, groups[0], 2, "the domain and its alias are one group")

		// Through a batch: the items on the domain and on its alias never run at once
		most := meet(t, 2, inst)
		require.NoError(t, h.Handle(ctx, delivery(
			Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "aliased-1", Name: "L1.docs-note", AsOf: t0},
			Item{Op: OpEnsure, Instance: alias, ExternalID: "aliased-2", Name: "L2.docs-note", AsOf: t0},
		)))
		assert.Equal(t, 1, *most)
	})
}

// An unhandled copy is the one file two externalIds can name. Taken in first,
// it keeps its place and the remove of the source leaves it alone; removed
// first, it is gone and the ensure makes another file: only the order of the
// batch tells which.
func TestOneFileUnderTwoExternalIDsInOneBatch(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	config.GetConfig().RabbitMQ.Exchanges = []config.RabbitExchange{{Queues: []config.RabbitQueue{{Name: Queue, Workers: 8}}}}
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Docs"}
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	asOf := time.Now().UTC().Add(-time.Minute)
	source, err := Ensure(inst, b, &Item{ExternalID: "src", Name: "Plan.docs-note", Role: "owner", AsOf: asOf}, nil)
	require.NoError(t, err)
	copied, err := vfs.CreateFileDocCopy(source, "", "Plan (copy).docs-note")
	require.NoError(t, err)
	require.NoError(t, inst.VFS().CopyFile(source, copied))
	now := time.Now().UTC()
	items := []Item{
		{Op: OpEnsure, Instance: inst.Domain, ExternalID: "cp", FileID: copied.ID(), Name: "Plan (copy).docs-note", Role: "owner", AsOf: now},
		{Op: OpRemove, Instance: inst.Domain, ExternalID: "src", FileID: copied.ID(), AsOf: now},
	}
	require.NoError(t, NewHandler(nil).Handle(context.Background(), amqp.Delivery{RoutingKey: RoutingKeyBatch, Body: mustJSON(t, Batch{App: b.App, Mime: b.Mime, Folder: b.Folder, Items: items})}))
	cp, err := FindByExternalID(inst, "cp")
	require.NoError(t, err)
	require.NotNil(t, cp)
	assert.Equal(t, copied.ID(), cp.ID(), "the copy is taken in, not removed then made again")
}

// gatedLock calls enter before it asks for the lock, and leave once it is
// released.
type gatedLock struct {
	lock.ErrorRWLocker
	enter, leave func()
}

func (l *gatedLock) Lock() error {
	l.enter()
	return l.ErrorRWLocker.Lock()
}

func (l *gatedLock) Unlock() {
	l.ErrorRWLocker.Unlock()
	l.leave()
}
