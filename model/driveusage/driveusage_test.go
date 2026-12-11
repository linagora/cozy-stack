package driveusage

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/realtime"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

func TestScheduleReport(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance and a redis are required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	cli := useRedis(t)
	ctx := context.Background()
	useSettings(t, map[string]interface{}{"enabled": true, "window": "1m"})

	t.Run("SchedulesOneReportPerWindow", func(t *testing.T) {
		member := newInstance(t, newOrgID(), "")
		require.NoError(t, scheduleReport(ctx, cli, fileEvent(member)))
		require.NoError(t, scheduleReport(ctx, cli, fileEvent(member)))

		triggers := reportTriggers(t, member)
		require.Len(t, triggers, 1)
		assert.Equal(t, "@in", triggers[0].Infos().Type)
		assert.Equal(t, "1m2s", triggers[0].Infos().Arguments)
		ttl := cli.TTL(ctx, windowKey(member)).Val()
		assert.InDelta(t, time.Minute, ttl, float64(5*time.Second))
	})

	t.Run("KeepsOutAnInstanceWithoutOrganization", func(t *testing.T) {
		alone := newInstance(t, "", "")
		require.NoError(t, scheduleReport(ctx, cli, fileEvent(alone)))

		assert.Empty(t, reportTriggers(t, alone))
		ttl := cli.TTL(ctx, windowKey(alone)).Val()
		assert.InDelta(t, defaultWindow, ttl, float64(5*time.Second))
	})

	t.Run("KeepsOutAContextThatDoesNotReport", func(t *testing.T) {
		member := newInstance(t, newOrgID(), "")
		useSettings(t, map[string]interface{}{})
		require.NoError(t, scheduleReport(ctx, cli, fileEvent(member)))

		assert.Empty(t, reportTriggers(t, member))
		ttl := cli.TTL(ctx, windowKey(member)).Val()
		assert.InDelta(t, defaultWindow, ttl, float64(5*time.Second))
	})

	t.Run("ClosesTheWindowOnAnError", func(t *testing.T) {
		missing := &realtime.Event{
			Domain: "missing-" + newOrgID() + ".cozy.local",
			Verb:   realtime.EventCreate,
			Doc:    &vfs.FileDoc{},
		}
		require.Error(t, scheduleReport(ctx, cli, missing))

		assert.Zero(t, cli.Exists(ctx, windowKey(missing)).Val())
	})
}

func TestListen(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance and a redis are required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	cli := useRedis(t)
	useSettings(t, map[string]interface{}{"enabled": true, "window": "1m"})
	// Created before listening: their own file events would open windows.
	member := newInstance(t, newOrgID(), "")
	other := newInstance(t, newOrgID(), "")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	sub := realtime.GetHub().SubscribeFirehose()
	go func() {
		defer close(done)
		listen(ctx, cli, sub)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	hub := realtime.GetHub()
	hub.Publish(other, realtime.EventCreate, &couchdb.JSONDoc{Type: "io.cozy.contacts", M: map[string]interface{}{"_id": "contact"}}, nil)
	hub.Publish(other, realtime.EventUpdate, &vfs.FileDoc{DocName: "b", ByteSize: 3}, &vfs.FileDoc{DocName: "a", ByteSize: 3})
	hub.Publish(member, realtime.EventCreate, &vfs.Version{DocID: "file/version"}, nil)

	// The events are read in order: once the version opened its window, the
	// other events were read too.
	assert.Eventually(t, func() bool {
		return cli.Exists(ctx, windowKey(member)).Val() == 1
	}, 5*time.Second, 20*time.Millisecond)
	assert.Eventually(t, func() bool {
		triggers, err := job.System().GetAllTriggers(member)
		return err == nil && len(triggers) > 0
	}, 5*time.Second, 20*time.Millisecond)
	assert.Len(t, reportTriggers(t, member), 1)
	assert.Zero(t, cli.Exists(ctx, windowKey(other)).Val())
	assert.Empty(t, reportTriggers(t, other))
}

func TestChangesUsage(t *testing.T) {
	file := func(size int64, trashed bool) *vfs.FileDoc {
		return &vfs.FileDoc{DocName: "a", ByteSize: size, Trashed: trashed}
	}
	tests := []struct {
		name        string
		verb        string
		doc, oldDoc realtime.Doc
		want        bool
	}{
		{"FileCreate", realtime.EventCreate, file(3, false), nil, true},
		{"FileRename", realtime.EventUpdate, &vfs.FileDoc{DocName: "b", ByteSize: 3}, file(3, false), false},
		{"FileSizeChange", realtime.EventUpdate, file(4, false), file(3, false), true},
		{"FileTrashed", realtime.EventUpdate, file(3, true), file(3, false), true},
		{"FileUpdateWithoutOldDoc", realtime.EventUpdate, file(3, false), nil, true},
		{"FileDelete", realtime.EventDelete, file(3, false), nil, true},
		{"FileNotify", realtime.EventNotify, file(3, false), nil, false},
		{"DirUpdate", realtime.EventUpdate, &vfs.DirDoc{DocName: "b"}, &vfs.DirDoc{DocName: "a"}, false},
		{"VersionCreate", realtime.EventCreate, &vfs.Version{ByteSize: 3}, nil, true},
		{"VersionUpdateSameSize", realtime.EventUpdate, &vfs.Version{ByteSize: 3, Tags: []string{"a"}}, &vfs.Version{ByteSize: 3}, false},
		{"JSONFile", realtime.EventUpdate, &couchdb.JSONDoc{Type: consts.Files}, nil, true},
		{"OtherDoctype", realtime.EventCreate, &couchdb.JSONDoc{Type: "io.cozy.contacts"}, nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := &realtime.Event{Verb: tt.verb, Doc: tt.doc, OldDoc: tt.oldDoc}
			assert.Equal(t, tt.want, changesUsage(e))
		})
	}
}

func TestSweep(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance and a redis are required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	cli := useRedis(t)
	ctx := context.Background()
	useSettings(t, map[string]interface{}{"enabled": true})
	require.NoError(t, cli.Del(ctx, sweepKey).Err())
	t.Cleanup(func() { cli.Del(ctx, sweepKey) })
	// The sweep covers every instance of the test CouchDB: a mock broker
	// keeps their jobs out of the workers.
	broker := job.NewBrokerMock(t)
	broker.On("PushJob", mock.Anything, mock.Anything).Return(&job.Job{}, nil)

	member := newInstance(t, newOrgID(), "")
	alone := newInstance(t, "", "")
	require.NoError(t, sweep(ctx, cli, broker))
	require.NoError(t, sweep(ctx, cli, broker))

	assert.Equal(t, 1, reportsPushed(broker, member))
	assert.Zero(t, reportsPushed(broker, alone))
	ttl := cli.TTL(ctx, sweepKey).Val()
	assert.InDelta(t, sweepEvery, ttl, float64(time.Minute))
}

func TestSweepKeepsItsLeaseOnAFailedPush(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance and a redis are required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	cli := useRedis(t)
	ctx := context.Background()
	useSettings(t, map[string]interface{}{"enabled": true})
	require.NoError(t, cli.Del(ctx, sweepKey).Err())
	t.Cleanup(func() { cli.Del(ctx, sweepKey) })
	pushErr := errors.New("no broker")
	broker := job.NewBrokerMock(t)
	broker.On("PushJob", mock.Anything, mock.Anything).Return(nil, pushErr)

	member := newInstance(t, newOrgID(), "")
	other := newInstance(t, newOrgID(), "")
	require.ErrorIs(t, sweep(ctx, cli, broker), pushErr)

	// A failed push does not stop the walk.
	assert.Equal(t, 1, reportsPushed(broker, member))
	assert.Equal(t, 1, reportsPushed(broker, other))
	ttl := cli.TTL(ctx, sweepKey).Val()
	assert.InDelta(t, sweepLease, ttl, float64(time.Minute))
}

func useRedis(t *testing.T) redis.UniversalClient {
	t.Helper()
	opt, err := redis.ParseURL("redis://localhost:6379/15")
	require.NoError(t, err)
	cli := redis.NewClient(opt)
	require.NoError(t, cli.Ping(context.Background()).Err())
	t.Cleanup(func() { cli.Close() })
	return cli
}

func fileEvent(inst *instance.Instance) *realtime.Event {
	return &realtime.Event{
		Cluster: inst.DBCluster(),
		Domain:  inst.Domain,
		Prefix:  inst.DBPrefix(),
		Verb:    realtime.EventCreate,
		Doc:     &vfs.FileDoc{},
	}
}

func reportTriggers(t *testing.T, inst *instance.Instance) []job.Trigger {
	t.Helper()
	triggers, err := job.System().GetAllTriggers(inst)
	require.NoError(t, err)
	var reports []job.Trigger
	for _, trigger := range triggers {
		if trigger.Infos().WorkerType == WorkerReport {
			reports = append(reports, trigger)
		}
	}
	return reports
}

func reportsPushed(broker *job.BrokerMock, inst *instance.Instance) int {
	n := 0
	for _, call := range broker.Calls {
		db := call.Arguments.Get(0).(*instance.Instance)
		req := call.Arguments.Get(1).(*job.JobRequest)
		if db.Domain == inst.Domain && req.WorkerType == WorkerReport {
			n++
		}
	}
	return n
}
