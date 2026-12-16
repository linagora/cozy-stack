package job_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/cozy/cozy-stack/pkg/realtime"
	"github.com/cozy/cozy-stack/pkg/utils"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type testDoc struct {
	id      string
	rev     string
	doctype string
}

// fakeFilePather is used to force a cached value for the fullpath of a FileDoc
type fakeFilePather struct {
	Fullpath string
}

func TestRedisScheduler(t *testing.T) {
	const redisURL = "redis://localhost:6379/15"

	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	testInstance := setup.GetTestInstance()

	opts, _ := redis.ParseURL(redisURL)
	client := redis.NewClient(opts)
	t.Cleanup(func() {
		_ = client.Del(context.Background(), job.TriggersKey, job.SchedKey)
	})

	t.Run("RedisSchedulerWithTimeTriggers", func(t *testing.T) {
		var wAt sync.WaitGroup
		var wIn sync.WaitGroup
		bro := job.NewMemBroker()
		assert.NoError(t, bro.StartWorkers(job.WorkersList{
			{
				WorkerType:   "worker",
				Concurrency:  1,
				MaxExecCount: 1,
				Timeout:      1 * time.Millisecond,
				WorkerFunc: func(ctx *job.TaskContext) error {
					var msg string
					if err := ctx.UnmarshalMessage(&msg); err != nil {
						return err
					}
					switch msg {
					case "@at":
						wAt.Done()
					case "@in":
						wIn.Done()
					}
					return nil
				},
			},
		}))

		msg1, _ := job.NewMessage("@at")
		msg2, _ := job.NewMessage("@in")

		wAt.Add(1) // 1 time in @at
		wIn.Add(1) // 1 time in @in

		at := job.TriggerInfos{
			Type:       "@at",
			Arguments:  time.Now().Add(2 * time.Second).Format(time.RFC3339),
			WorkerType: "worker",
		}
		in := job.TriggerInfos{
			Type:       "@in",
			Arguments:  "1s",
			WorkerType: "worker",
		}

		sch := job.NewRedisScheduler(client)
		defer func() {
			assert.NoError(t, sch.ShutdownScheduler(context.Background()))
		}()
		assert.NoError(t, sch.StartScheduler(bro))
		time.Sleep(50 * time.Millisecond)

		// Clear the existing triggers before testing with our triggers
		ts, err := sch.GetAllTriggers(testInstance)
		assert.NoError(t, err)
		for _, trigger := range ts {
			err = sch.DeleteTrigger(testInstance, trigger.ID())
			assert.NoError(t, err)
		}

		tat, err := job.NewTrigger(testInstance, at, msg1)
		assert.NoError(t, err)
		err = sch.AddTrigger(tat)
		assert.NoError(t, err)
		atID := tat.Infos().TID

		tin, err := job.NewTrigger(testInstance, in, msg2)
		assert.NoError(t, err)
		err = sch.AddTrigger(tin)
		assert.NoError(t, err)
		inID := tin.Infos().TID

		ts, err = sch.GetAllTriggers(testInstance)
		assert.NoError(t, err)
		assert.Len(t, ts, 2)

		for _, trigger := range ts {
			switch trigger.Infos().TID {
			case atID:
				assert.True(t, tat.Infos().Metadata.CreatedAt.Equal(trigger.Infos().Metadata.CreatedAt))
				assert.True(t, tat.Infos().Metadata.UpdatedAt.Equal(trigger.Infos().Metadata.UpdatedAt))

				tat.Infos().Metadata = nil
				trigger.Infos().Metadata = nil
				assert.Equal(t, tat.Infos(), trigger.Infos())
			case inID:
				assert.True(t, tin.Infos().Metadata.CreatedAt.Equal(trigger.Infos().Metadata.CreatedAt))
				assert.True(t, tin.Infos().Metadata.UpdatedAt.Equal(trigger.Infos().Metadata.UpdatedAt))

				tin.Infos().Metadata = nil
				trigger.Infos().Metadata = nil
				assert.Equal(t, tin.Infos(), trigger.Infos())
			default:
				// Just ignore the @event trigger for generating thumbnails
				infos := trigger.Infos()
				if infos.Type != "@event" || infos.WorkerType != "thumbnail" {
					t.Fatalf("unknown trigger ID %s", trigger.Infos().TID)
				}
			}
		}

		done := make(chan bool)
		go func() {
			wAt.Wait()
			done <- true
		}()

		go func() {
			wIn.Wait()
			done <- true
		}()

		for i := 0; i < 2; i++ {
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatalf("Timeout")
			}
		}

		// Workers can finish before the scheduler deletes their triggers.
		assert.EventuallyWithT(t, func(c *assert.CollectT) {
			_, err := sch.GetTrigger(testInstance, atID)
			assert.ErrorIs(c, err, job.ErrNotFoundTrigger)

			_, err = sch.GetTrigger(testInstance, inID)
			assert.ErrorIs(c, err, job.ErrNotFoundTrigger)
		}, 2*time.Second, 10*time.Millisecond)
	})

	t.Run("RedisSchedulerWithCronTriggers", func(t *testing.T) {
		err := client.Del(context.Background(), job.TriggersKey, job.SchedKey).Err()
		assert.NoError(t, err)

		bro := newMockBroker()
		sch := job.NewRedisScheduler(client)
		defer func() {
			assert.NoError(t, sch.ShutdownScheduler(context.Background()))
		}()
		assert.NoError(t, sch.StartScheduler(bro))

		msg, _ := job.NewMessage("@cron")

		infos := job.TriggerInfos{
			Type:       "@cron",
			Arguments:  "*/3 * * * * *",
			WorkerType: "incr",
		}
		trigger, err := job.NewTrigger(testInstance, infos, msg)
		assert.NoError(t, err)
		err = sch.AddTrigger(trigger)
		assert.NoError(t, err)

		now := time.Now().UTC().Unix()
		for i := int64(0); i < 15; i++ {
			err = sch.PollScheduler(now + i + 4)
			assert.NoError(t, err)
		}
		count, _ := bro.WorkerQueueLen("incr")
		assert.Equal(t, 6, count)
	})

	t.Run("RedisPollFromSchedKey", func(t *testing.T) {
		err := client.Del(context.Background(), job.TriggersKey, job.SchedKey).Err()
		assert.NoError(t, err)

		bro := newMockBroker()
		sch := job.NewRedisScheduler(client)
		defer func() {
			assert.NoError(t, sch.ShutdownScheduler(context.Background()))
		}()
		assert.NoError(t, sch.StartScheduler(bro))

		now := time.Now()
		msg, _ := job.NewMessage("@at")

		at := job.TriggerInfos{
			Type:       "@at",
			Arguments:  now.Format(time.RFC3339),
			WorkerType: "incr",
		}

		tat, err := job.NewTrigger(testInstance, at, msg)
		assert.NoError(t, err)

		err = couchdb.CreateDoc(testInstance, tat.Infos())
		assert.NoError(t, err)

		ts := now.UTC().Unix()
		key := testInstance.DBPrefix() + "/" + tat.ID()
		err = client.ZAdd(context.Background(), job.SchedKey, redis.Z{
			Score:  float64(ts + 1),
			Member: key,
		}).Err()
		assert.NoError(t, err)

		err = sch.PollScheduler(ts + 2)
		assert.NoError(t, err)
		<-time.After(1 * time.Millisecond)
		count, _ := bro.WorkerQueueLen("incr")
		assert.Equal(t, 0, count)

		err = sch.PollScheduler(ts + 13)
		assert.NoError(t, err)
		<-time.After(1 * time.Millisecond)
		count, _ = bro.WorkerQueueLen("incr")
		assert.Equal(t, 1, count)
	})

	t.Run("RedisTriggerEvent", func(t *testing.T) {
		err := client.Del(context.Background(), job.TriggersKey, job.SchedKey).Err()
		assert.NoError(t, err)

		bro := newMockBroker()
		sch := job.NewRedisScheduler(client)
		defer func() {
			assert.NoError(t, sch.ShutdownScheduler(context.Background()))
		}()
		assert.NoError(t, sch.StartScheduler(bro))

		evTrigger := job.TriggerInfos{
			Type:       "@event",
			Arguments:  "io.cozy.event.test:CREATED",
			WorkerType: "incr",
		}

		tri, err := job.NewTrigger(testInstance, evTrigger, nil)
		assert.NoError(t, err)
		assert.NoError(t, sch.AddTrigger(tri))

		realtime.GetHub().Publish(testInstance, realtime.EventCreate,
			&testDoc{id: "foo", doctype: "io.cozy.event.test"}, nil)

		time.Sleep(1 * time.Second)

		count, _ := bro.WorkerQueueLen("incr")
		require.Equal(t, 1, count)

		var evt struct {
			Domain string `json:"domain"`
			Prefix string `json:"prefix"`
			Verb   string `json:"verb"`
		}
		var data string
		err = bro.jobs[0].Event.Unmarshal(&evt)
		assert.NoError(t, err)
		err = bro.jobs[0].Message.Unmarshal(&data)
		assert.NoError(t, err)

		assert.Equal(t, evt.Domain, testInstance.Domain)
		assert.Equal(t, evt.Verb, "CREATED")

		realtime.GetHub().Publish(testInstance, realtime.EventUpdate,
			&testDoc{id: "foo", doctype: "io.cozy.event.test"}, nil)

		realtime.GetHub().Publish(testInstance, realtime.EventCreate,
			&testDoc{id: "foo", doctype: "io.cozy.event.test.bad"}, nil)

		time.Sleep(10 * time.Millisecond)

		count, _ = bro.WorkerQueueLen("incr")
		assert.Equal(t, 1, count)
	})

	t.Run("PrivatePublicLinkEvent", func(t *testing.T) {
		received := make(chan string, 4)
		bro := job.NewMemBroker()
		require.NoError(t, bro.StartWorkers(job.WorkersList{{
			WorkerType: "private-event-test", Concurrency: 1, MaxExecCount: 1, Timeout: time.Second,
			WorkerFunc: func(ctx *job.TaskContext) error {
				var event struct {
					Doc struct {
						ID string `json:"_id"`
					} `json:"doc"`
				}
				if err := ctx.UnmarshalEvent(&event); err != nil {
					return err
				}
				received <- event.Doc.ID
				return nil
			},
		}}))
		t.Cleanup(func() { require.NoError(t, bro.ShutdownWorkers(context.Background())) })
		sch := job.NewRedisScheduler(client)
		require.NoError(t, sch.StartScheduler(bro))
		t.Cleanup(func() { require.NoError(t, sch.ShutdownScheduler(context.Background())) })
		// Simulate a previously saved trigger, bypassing new-trigger validation.
		trigger, err := job.NewEventTrigger(&job.TriggerInfos{
			Type: "@event", WorkerType: "private-event-test",
			Arguments: consts.PublicLinkEvents + " io.cozy.foos",
			Domain:    testInstance.DomainName(), Prefix: testInstance.DBPrefix(), Cluster: testInstance.DBCluster(),
		})
		require.NoError(t, err)
		require.NoError(t, sch.AddTrigger(trigger))
		t.Cleanup(func() { require.NoError(t, sch.DeleteTrigger(testInstance, trigger.ID())) })
		control := &couchdb.JSONDoc{Type: "io.cozy.foos", M: map[string]interface{}{"_id": "control"}}
		private := &couchdb.JSONDoc{Type: consts.PublicLinkEvents, M: map[string]interface{}{"_id": "private", "ip": "192.0.2.1"}}
		realtime.GetHub().Publish(testInstance, realtime.EventCreate, control, nil)
		select {
		case id := <-received:
			require.Equal(t, "control", id)
		case <-time.After(5 * time.Second):
			t.Fatal("control event not delivered")
		}
		realtime.GetHub().Publish(testInstance, realtime.EventCreate, private, nil)
		select {
		case id := <-received:
			t.Fatalf("private event delivered: %s", id)
		case <-time.After(300 * time.Millisecond):
		}
	})

	t.Run("RedisTriggerEventForDirectories", func(t *testing.T) {
		err := client.Del(context.Background(), job.TriggersKey, job.SchedKey).Err()
		assert.NoError(t, err)

		bro := newMockBroker()
		sch := job.NewRedisScheduler(client)
		defer func() {
			assert.NoError(t, sch.ShutdownScheduler(context.Background()))
		}()
		assert.NoError(t, sch.StartScheduler(bro))

		dir := &vfs.DirDoc{
			Type:      "directory",
			DocName:   "foo",
			DirID:     consts.RootDirID,
			CreatedAt: time.Now(),
			UpdatedAt: time.Now(),
			Fullpath:  "/foo",
		}
		err = testInstance.VFS().CreateDirDoc(dir)
		assert.NoError(t, err)

		evTrigger := job.TriggerInfos{
			Type:       "@event",
			Arguments:  "io.cozy.files:CREATED:" + dir.DocID,
			WorkerType: "incr",
		}
		tri, err := job.NewTrigger(testInstance, evTrigger, nil)
		assert.NoError(t, err)
		assert.NoError(t, sch.AddTrigger(tri))

		time.Sleep(1 * time.Second)
		count, _ := bro.WorkerQueueLen("incr")
		require.Equal(t, 0, count)

		barID := utils.RandomString(10)
		realtime.GetHub().Publish(testInstance, realtime.EventCreate,
			&vfs.DirDoc{
				Type:      "directory",
				DocID:     barID,
				DocRev:    "1-" + utils.RandomString(10),
				DocName:   "bar",
				DirID:     dir.DocID,
				CreatedAt: time.Now(),
				UpdatedAt: time.Now(),
				Fullpath:  "/foo/bar",
			}, nil)

		time.Sleep(100 * time.Millisecond)
		count, _ = bro.WorkerQueueLen("incr")
		assert.Equal(t, 1, count)

		bazID := utils.RandomString(10)
		baz := &vfs.FileDoc{
			Type:      "file",
			DocID:     bazID,
			DocRev:    "1-" + utils.RandomString(10),
			DocName:   "baz",
			DirID:     barID,
			CreatedAt: time.Now(),
			UpdatedAt: time.Now(),
			ByteSize:  42,
			Mime:      "application/json",
			Class:     "application",
			Trashed:   false,
		}
		ffp := fakeFilePather{"/foo/bar/baz"}
		p, err := baz.Path(ffp)
		assert.NoError(t, err)
		assert.Equal(t, "/foo/bar/baz", p)

		realtime.GetHub().Publish(testInstance, realtime.EventCreate, baz, nil)

		time.Sleep(100 * time.Millisecond)
		count, _ = bro.WorkerQueueLen("incr")
		assert.Equal(t, 2, count)

		// Simulate that /foo/bar/baz is moved to /quux
		quux := &vfs.FileDoc{
			Type:      "file",
			DocID:     bazID,
			DocRev:    "2-" + utils.RandomString(10),
			DocName:   "quux",
			DirID:     consts.RootDirID,
			CreatedAt: baz.CreatedAt,
			UpdatedAt: time.Now(),
			ByteSize:  42,
			Mime:      "application/json",
			Class:     "application",
			Trashed:   false,
		}
		ffp = fakeFilePather{"/quux"}
		p, err = quux.Path(ffp)
		assert.NoError(t, err)
		assert.Equal(t, "/quux", p)

		realtime.GetHub().Publish(testInstance, realtime.EventCreate, quux, baz)

		time.Sleep(100 * time.Millisecond)
		count, _ = bro.WorkerQueueLen("incr")
		assert.Equal(t, 3, count)
	})

	t.Run("RedisSchedulerWithDebounce", func(t *testing.T) {
		err := client.Del(context.Background(), job.TriggersKey, job.SchedKey).Err()
		assert.NoError(t, err)

		bro := newMockBroker()
		sch := job.NewRedisScheduler(client)
		defer func() {
			assert.NoError(t, sch.ShutdownScheduler(context.Background()))
		}()
		assert.NoError(t, sch.StartScheduler(bro))

		evTrigger := job.TriggerInfos{
			Type:       "@event",
			Arguments:  "io.cozy.debounce.test:CREATED io.cozy.debounce.more:CREATED",
			WorkerType: "incr",
			Debounce:   "4s",
		}
		tri, err := job.NewTrigger(testInstance, evTrigger, nil)
		assert.NoError(t, err)
		assert.NoError(t, sch.AddTrigger(tri))

		doc := testDoc{
			id:      "foo",
			doctype: "io.cozy.debounce.test",
		}

		doc2 := testDoc{
			id:      "foo",
			doctype: "io.cozy.debounce.more",
		}

		for i := 0; i < 10; i++ {
			time.Sleep(600 * time.Millisecond)
			realtime.GetHub().Publish(testInstance, realtime.EventCreate, &doc, nil)
		}

		time.Sleep(5000 * time.Millisecond)
		count, _ := bro.WorkerQueueLen("incr")
		assert.Equal(t, 2, count)

		realtime.GetHub().Publish(testInstance, realtime.EventCreate, &doc, nil)
		realtime.GetHub().Publish(testInstance, realtime.EventCreate, &doc2, nil)
		time.Sleep(5000 * time.Millisecond)
		count, _ = bro.WorkerQueueLen("incr")
		assert.Equal(t, 3, count)
	})

	t.Run("RedisSkipsAtTriggerOfUnknownWorker", func(t *testing.T) {
		require.NoError(t, client.Del(context.Background(), job.TriggersKey, job.SchedKey).Err())
		ran := make(chan struct{}, 1)
		bro := job.NewMemBroker()
		require.NoError(t, bro.StartWorkers(job.WorkersList{{
			WorkerType:   "known",
			Concurrency:  1,
			MaxExecCount: 1,
			Timeout:      time.Second,
			WorkerFunc:   func(*job.TaskContext) error { ran <- struct{}{}; return nil },
		}}))
		sch := job.NewRedisScheduler(client)
		require.NoError(t, sch.StartScheduler(bro))
		defer func() { assert.NoError(t, sch.ShutdownScheduler(context.Background())) }()

		unknown, err := job.NewTrigger(testInstance, job.TriggerInfos{Type: "@in", WorkerType: "unknown", Arguments: "1s"}, nil)
		require.NoError(t, err)
		require.NoError(t, sch.AddTrigger(unknown))
		stale, err := job.NewTrigger(testInstance, job.TriggerInfos{Type: "@in", WorkerType: "unknown", Arguments: "1s"}, nil)
		require.NoError(t, err)
		stale.Infos().Metadata.CreatedAt = time.Now().Add(-25 * time.Hour)
		require.NoError(t, sch.AddTrigger(stale))
		known, err := job.NewTrigger(testInstance, job.TriggerInfos{Type: "@in", WorkerType: "known", Arguments: "2s"}, nil)
		require.NoError(t, err)
		require.NoError(t, sch.AddTrigger(known))

		require.NoError(t, sch.PollScheduler(time.Now().UTC().Unix()+5))
		select {
		case <-ran:
		case <-time.After(5 * time.Second):
			t.Fatal("the trigger after the one of an unknown worker did not run")
		}
		_, err = sch.GetTrigger(testInstance, unknown.ID())
		assert.NoError(t, err, "kept for a stack that knows its worker")
		_, err = sch.GetTrigger(testInstance, stale.ID())
		assert.ErrorIs(t, err, job.ErrNotFoundTrigger, "dropped once a day late")
		require.NoError(t, sch.DeleteTrigger(testInstance, unknown.ID()))
	})

	t.Run("RedisFailureLeavesNoTriggerDoc", func(t *testing.T) {
		down := redis.NewClient(&redis.Options{Addr: "localhost:1", MaxRetries: -1})
		sch := job.NewRedisScheduler(down)
		infos := job.TriggerInfos{Type: "@in", WorkerType: "redis-down", Arguments: "1h"}
		trigger, err := job.NewTrigger(testInstance, infos, nil)
		require.NoError(t, err)
		require.Error(t, sch.AddTrigger(trigger))
		assert.False(t, sch.HasTrigger(testInstance, infos), "an unscheduled trigger must not look pending")
	})
}

func (t *testDoc) ID() string      { return t.id }
func (t *testDoc) Rev() string     { return t.rev }
func (t *testDoc) DocType() string { return t.doctype }

type mockBroker struct {
	l    *sync.Mutex
	jobs []*job.JobRequest
}

func newMockBroker() *mockBroker {
	return &mockBroker{
		l:    new(sync.Mutex),
		jobs: []*job.JobRequest{},
	}
}

func (b *mockBroker) StartWorkers(workersList job.WorkersList) error {
	return nil
}

func (b *mockBroker) ShutdownWorkers(ctx context.Context) error {
	return nil
}

func (b *mockBroker) PushJob(db prefixer.Prefixer, request *job.JobRequest) (*job.Job, error) {
	b.l.Lock()

	b.jobs = append(b.jobs, request)

	b.l.Unlock()
	return nil, nil
}

func (b *mockBroker) WorkerQueueLen(workerType string) (int, error) {
	count := 0
	b.l.Lock()

	for _, job := range b.jobs {
		if job.WorkerType == workerType {
			count++
		}
	}

	b.l.Unlock()

	return count, nil
}

func (b *mockBroker) WorkerIsReserved(workerType string) (bool, error) {
	return false, nil
}

func (b *mockBroker) WorkersTypes() []string {
	return []string{}
}

func (d fakeFilePather) FilePath(doc *vfs.FileDoc) (string, error) {
	return d.Fullpath, nil
}
