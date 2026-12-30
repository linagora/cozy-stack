package job_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/limits"
	"github.com/cozy/cozy-stack/pkg/metadata"
	"github.com/cozy/cozy-stack/pkg/realtime"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMemScheduler(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	setup := testutils.NewSetup(t, t.Name())
	testInstance := setup.GetTestInstance()

	t.Run("TriggersBadArguments", func(t *testing.T) {
		var err error
		_, err = job.NewTrigger(testInstance, job.TriggerInfos{
			Type:      "@at",
			Arguments: "garbage",
		}, nil)
		assert.Error(t, err)

		_, err = job.NewTrigger(testInstance, job.TriggerInfos{
			Type:      "@in",
			Arguments: "garbage",
		}, nil)
		assert.Error(t, err)

		_, err = job.NewTrigger(testInstance, job.TriggerInfos{
			Type:      "@unknown",
			Arguments: "",
		}, nil)
		if assert.Error(t, err) {
			assert.Equal(t, job.ErrUnknownTrigger, err)
		}
	})

	t.Run("MemSchedulerWithDebounce", func(t *testing.T) {
		var called int32
		bro := job.NewMemBroker()
		assert.NoError(t, bro.StartWorkers(job.WorkersList{
			{
				WorkerType:   "worker",
				Concurrency:  1,
				MaxExecCount: 1,
				Timeout:      1 * time.Millisecond,
				WorkerFunc: func(_ *job.TaskContext) error {
					atomic.AddInt32(&called, 1)
					return nil
				},
			},
		}))

		msg, _ := job.NewMessage("@event")
		ti := job.TriggerInfos{
			Type:       "@event",
			Arguments:  "io.cozy.testdebounce io.cozy.moredebounce",
			Debounce:   "2s",
			WorkerType: "worker",
			Message:    msg,
		}

		var triggers []job.Trigger
		triggersInfos := []job.TriggerInfos{ti}
		sch := job.NewMemScheduler()
		if !assert.NoError(t, sch.StartScheduler(bro)) {
			return
		}

		// Clear the existing triggers before testing with our triggers
		ts, err := sch.GetAllTriggers(testInstance)
		assert.NoError(t, err)
		for _, trigger := range ts {
			err = sch.DeleteTrigger(testInstance, trigger.ID())
			assert.NoError(t, err)
		}

		for _, infos := range triggersInfos {
			trigger, err := job.NewTrigger(testInstance, infos, msg)
			require.NoError(t, err)

			err = sch.AddTrigger(trigger)
			require.NoError(t, err)

			triggers = append(triggers, trigger)
		}

		ts, err = sch.GetAllTriggers(testInstance)
		assert.NoError(t, err)
		assert.Len(t, ts, len(triggers))

		doc := &couchdb.JSONDoc{
			Type: "io.cozy.testdebounce",
			M: map[string]interface{}{
				"_id":  "test-id",
				"_rev": "1-xxabxx",
				"test": "value",
			},
		}

		// Wait for the jobs instead of counting them at fixed times: pushing a
		// job writes to CouchDB, which can delay the next window on a slow CI.
		calls := func() int32 { return atomic.LoadInt32(&called) }
		publish := func(d *couchdb.JSONDoc) {
			realtime.GetHub().Publish(testInstance, realtime.EventCreate, d, nil)
		}

		// The trigger subscribes to the realtime hub in a goroutine: send events
		// until it runs a job, then let its last window close.
		require.Eventually(t, func() bool {
			publish(doc)
			return calls() > 0
		}, 10*time.Second, 100*time.Millisecond)
		time.Sleep(3 * time.Second) // Longer than the debounce
		base := calls()

		// Events of both doctypes in the same window give one job
		doc2 := doc.Clone().(*couchdb.JSONDoc)
		doc2.Type = "io.cozy.moredebounce"
		for i := 0; i < 12; i++ {
			publish(doc)
			publish(doc2)
		}
		require.Eventually(t, func() bool { return calls() == base+1 }, 10*time.Second, 50*time.Millisecond)
		time.Sleep(3 * time.Second)
		require.Equal(t, base+1, calls())

		// New events don't extend the window: a stream longer than it gives
		// several jobs
		for i := 0; i < 24; i++ {
			time.Sleep(200 * time.Millisecond)
			publish(doc)
		}
		require.Eventually(t, func() bool { return calls() >= base+3 }, 10*time.Second, 50*time.Millisecond)

		for _, trigger := range triggers {
			err = sch.DeleteTrigger(testInstance, trigger.ID())
			assert.NoError(t, err)
		}

		err = sch.ShutdownScheduler(context.Background())
		assert.NoError(t, err)
	})

	t.Run("OneShotTriggerIsDeletedOnceFired", func(t *testing.T) {
		var called int32
		bro := job.NewMemBroker()
		require.NoError(t, bro.StartWorkers(job.WorkersList{{
			WorkerType:   "one-shot",
			Concurrency:  1,
			MaxExecCount: 1,
			Timeout:      time.Second,
			WorkerFunc: func(_ *job.TaskContext) error {
				atomic.AddInt32(&called, 1)
				return nil
			},
		}}))
		sch := job.NewMemScheduler()
		require.NoError(t, sch.StartScheduler(bro))
		t.Cleanup(func() { _ = sch.ShutdownScheduler(context.Background()) })

		infos := job.TriggerInfos{Type: "@in", WorkerType: "one-shot", Arguments: "10ms"}
		trigger, err := job.NewTrigger(testInstance, infos, nil)
		require.NoError(t, err)
		require.NoError(t, sch.AddTrigger(trigger))
		require.Eventually(t, func() bool {
			return atomic.LoadInt32(&called) == 1 && !sch.HasTrigger(testInstance, infos)
		}, 5*time.Second, 10*time.Millisecond, "a fired @in trigger no longer counts as pending")
		_, err = sch.GetTrigger(testInstance, trigger.ID())
		require.ErrorIs(t, err, job.ErrNotFoundTrigger)
	})

	t.Run("OneShotTriggerWhoseJobIsRefused", func(t *testing.T) {
		// fire runs an @in trigger on the broker, and tells if its document
		// stays in CouchDB for the next start of the stack.
		fire := func(t *testing.T, bro job.Broker, infos job.TriggerInfos) bool {
			sch := job.NewMemScheduler()
			require.NoError(t, sch.StartScheduler(bro))
			t.Cleanup(func() { _ = sch.ShutdownScheduler(context.Background()) })
			trigger, err := job.NewTrigger(testInstance, infos, nil)
			require.NoError(t, err)
			require.NoError(t, sch.AddTrigger(trigger))
			// By its ID: the scheduler may still write the infos of the trigger.
			id := trigger.ID()
			t.Cleanup(func() {
				var doc job.TriggerInfos
				if couchdb.GetDoc(testInstance, consts.Triggers, id, &doc) == nil {
					_ = couchdb.DeleteDoc(testInstance, &doc)
				}
			})
			gone := func() bool {
				var doc job.TriggerInfos
				return couchdb.IsNotFoundError(couchdb.GetDoc(testInstance, consts.Triggers, id, &doc))
			}
			deadline := time.Now().Add(500 * time.Millisecond)
			for time.Now().Before(deadline) {
				if gone() {
					return false
				}
				time.Sleep(20 * time.Millisecond)
			}
			return true
		}
		broker := func(t *testing.T, conf job.WorkerConfig) job.Broker {
			conf.Concurrency, conf.MaxExecCount, conf.Timeout = 1, 1, time.Second
			conf.WorkerFunc = func(_ *job.TaskContext) error { return nil }
			bro := job.NewMemBroker()
			require.NoError(t, bro.StartWorkers(job.WorkersList{&conf}))
			t.Cleanup(func() { _ = bro.ShutdownWorkers(context.Background()) })
			return bro
		}

		t.Run("KeptAtAStopOfTheStack", func(t *testing.T) {
			bro := broker(t, job.WorkerConfig{WorkerType: "one-shot-stopped"})
			// A stop of the stack shuts the workers down before the scheduler.
			require.NoError(t, bro.ShutdownWorkers(context.Background()))
			require.True(t, fire(t, bro, job.TriggerInfos{Type: "@in", WorkerType: "one-shot-stopped", Arguments: "10ms"}))
		})

		t.Run("KeptOnAPassingError", func(t *testing.T) {
			bro := broker(t, job.WorkerConfig{WorkerType: "one-shot-passing",
				BeforeHook: func(*job.Job) (bool, error) { return false, errors.New("couchdb is away") }})
			require.True(t, fire(t, bro, job.TriggerInfos{Type: "@in", WorkerType: "one-shot-passing", Arguments: "10ms"}))
		})

		t.Run("DeletedOnALimitReached", func(t *testing.T) {
			limiter := config.GetRateLimiter()
			t.Cleanup(func() { limiter.ResetCounter(testInstance, limits.JobNotificationType) })
			for limiter.CheckRateLimit(testInstance, limits.JobNotificationType) == nil {
			}
			bro := broker(t, job.WorkerConfig{WorkerType: "push"})
			require.False(t, fire(t, bro, job.TriggerInfos{Type: "@in", WorkerType: "push", Arguments: "10ms"}))
		})

		t.Run("KeptForAYoungUnknownWorker", func(t *testing.T) {
			bro := broker(t, job.WorkerConfig{WorkerType: "one-shot-known"})
			require.True(t, fire(t, bro, job.TriggerInfos{Type: "@in", WorkerType: "one-shot-unknown", Arguments: "10ms"}))
		})

		t.Run("DeletedForAnOldUnknownWorker", func(t *testing.T) {
			bro := broker(t, job.WorkerConfig{WorkerType: "one-shot-known"})
			old := metadata.New()
			old.CreatedAt = time.Now().Add(-25 * time.Hour)
			require.False(t, fire(t, bro, job.TriggerInfos{Type: "@in", WorkerType: "one-shot-unknown", Arguments: "10ms", Metadata: old}))
		})
	})

	t.Run("HasTriggerWhileOneShotTriggersFire", func(t *testing.T) {
		const n = 20
		var called int32
		bro := job.NewMemBroker()
		require.NoError(t, bro.StartWorkers(job.WorkersList{{
			WorkerType:   "one-shot-race",
			Concurrency:  1,
			MaxExecCount: 1,
			Timeout:      time.Second,
			WorkerFunc: func(_ *job.TaskContext) error {
				atomic.AddInt32(&called, 1)
				return nil
			},
		}}))
		sch := job.NewMemScheduler()
		require.NoError(t, sch.StartScheduler(bro))
		t.Cleanup(func() { _ = sch.ShutdownScheduler(context.Background()) })

		infos := job.TriggerInfos{Type: "@in", WorkerType: "one-shot-race", Arguments: "1ms"}
		done := make(chan struct{})
		go func() {
			for {
				select {
				case <-done:
					return
				default:
					sch.HasTrigger(testInstance, infos)
				}
			}
		}()
		defer close(done)
		for range n {
			trigger, err := job.NewTrigger(testInstance, infos, nil)
			require.NoError(t, err)
			require.NoError(t, sch.AddTrigger(trigger))
		}
		require.Eventually(t, func() bool { return atomic.LoadInt32(&called) == n }, 5*time.Second, 10*time.Millisecond)
	})
}
