package sharingactivity

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/couchdb/mango"
	"github.com/cozy/cozy-stack/pkg/metadata"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPurge(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	ctx := context.Background()
	now := time.Now()
	addDoc := func(t *testing.T, inst *instance.Instance, id string, at time.Time) {
		t.Helper()
		require.NoError(t, couchdb.CreateNamedDocWithDB(inst, &Activity{DocID: formatWindow(at) + "-sharing-" + id}))
	}

	t.Run("DeletesTheOldDocuments", func(t *testing.T) {
		inst := newInstance(t)
		for i := range purgeBatch + 1 {
			addDoc(t, inst, fmt.Sprintf("old%d", i), now.Add(-retention-time.Minute))
		}
		addDoc(t, inst, "recent", now.Add(-retention+time.Minute))

		require.NoError(t, purge(ctx, inst, now))
		docs := journal(t, inst)
		require.Len(t, docs, 1)
		assert.Contains(t, docs[0].ID(), "recent")
		assert.Len(t, triggersOf(t, inst, WorkerPurge), 1)
	})

	t.Run("StopsWhenTheJournalIsEmpty", func(t *testing.T) {
		inst := newInstance(t)
		require.NoError(t, purge(ctx, inst, now))
		addDoc(t, inst, "old", now.Add(-retention-time.Minute))
		require.NoError(t, purge(ctx, inst, now))
		assert.Empty(t, journal(t, inst))
		assert.Empty(t, triggersOf(t, inst, WorkerPurge))
	})

	t.Run("StopsWhenOnlyAnIndexRemains", func(t *testing.T) {
		inst := newInstance(t)
		addDoc(t, inst, "old", now.Add(-retention-time.Minute))
		index := mango.MakeIndex(consts.SharingsActivity, "by-window", mango.IndexDef{Fields: []string{"window_start"}})
		require.NoError(t, couchdb.DefineIndex(inst, index))
		require.NoError(t, purge(ctx, inst, now))
		assert.Empty(t, triggersOf(t, inst, WorkerPurge))
	})

	t.Run("SchedulesTheNextPurgeAfterAFailure", func(t *testing.T) {
		inst := newInstance(t)
		addDoc(t, inst, "old", now.Add(-retention-time.Minute))
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		require.ErrorIs(t, purge(cancelled, inst, now), context.Canceled)
		assert.Len(t, triggersOf(t, inst, WorkerPurge), 1)
	})

	addTrigger := func(t *testing.T, inst *instance.Instance, age time.Duration) string {
		t.Helper()
		md := metadata.New()
		md.CreatedAt = now.Add(-age)
		trigger, err := job.NewTrigger(inst, job.TriggerInfos{
			Type: "@in", WorkerType: WorkerPurge, Arguments: purgeDelay.String(), Metadata: md,
		}, nil)
		require.NoError(t, err)
		require.NoError(t, job.System().AddTrigger(trigger))
		return trigger.ID()
	}

	t.Run("SchedulesOnePurge", func(t *testing.T) {
		inst := newInstance(t)
		pending := addTrigger(t, inst, time.Hour)
		require.NoError(t, schedulePurge(inst))
		triggers := triggersOf(t, inst, WorkerPurge)
		require.Len(t, triggers, 1)
		assert.Equal(t, pending, triggers[0].ID())
	})

	t.Run("SchedulesTheNextPurgeFromTheRunningOne", func(t *testing.T) {
		inst := newInstance(t)
		running := addTrigger(t, inst, purgeDelay-time.Second)
		require.NoError(t, schedulePurge(inst))
		triggers := triggersOf(t, inst, WorkerPurge)
		require.Len(t, triggers, 2)
		assert.Contains(t, []string{triggers[0].ID(), triggers[1].ID()}, running)
	})

	t.Run("ReplacesAStaleTrigger", func(t *testing.T) {
		inst := newInstance(t)
		stale := addTrigger(t, inst, stalePurge)
		require.NoError(t, schedulePurge(inst))
		triggers := triggersOf(t, inst, WorkerPurge)
		require.Len(t, triggers, 1)
		assert.NotEqual(t, stale, triggers[0].ID())
	})
}
