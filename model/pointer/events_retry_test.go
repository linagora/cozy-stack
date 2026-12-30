package pointer

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

// laterRetries are the event messages the @in triggers of the instance push.
func laterRetries(t *testing.T, inst *instance.Instance) []eventMessage {
	t.Helper()
	triggers, err := job.System().GetAllTriggers(inst)
	require.NoError(t, err)
	var msgs []eventMessage
	for _, trigger := range triggers {
		infos := trigger.Infos()
		if infos.Type != "@in" || infos.WorkerType != WorkerEvents {
			continue
		}
		var msg eventMessage
		require.NoError(t, json.Unmarshal(infos.Message, &msg))
		msgs = append(msgs, msg)
	}
	return msgs
}

// runEvent runs the first try of a job of the event.
func runEvent(t *testing.T, inst *instance.Instance, msg eventMessage, pub *fakePublisher) error {
	t.Helper()
	raw, err := job.NewMessage(&msg)
	require.NoError(t, err)
	ctx, cancel := job.NewTaskContext(WorkerEvents+"/0", &job.Job{JobID: "job", Domain: inst.Domain, Message: raw}, inst)
	defer cancel()
	ctx.Publisher = pub
	return workEvent(ctx)
}

func retryInstance(t *testing.T) *instance.Instance {
	t.Helper()
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	return testutils.NewSetup(t, t.Name()).GetTestInstance()
}

func trashEvent(id string) eventMessage {
	return eventMessage{ID: id, Type: rabbitmq.RoutingKeyDriveFileTrashed,
		Data: fileData{ID: "f-" + id, Name: "Plan.docs-note", Metadata: map[string]string{"externalId": "doc"}, By: byOwner, UpdatedAt: time.Now().UTC()}}
}

// From the first failure, a trigger stored in CouchDB holds a retry: if the
// stack stops during the retries of the job, the event still leaves later,
// once, with its ID.
func TestAnEventOutlivesAStopDuringItsRetries(t *testing.T) {
	inst := retryInstance(t)
	down := errors.New("broker down")
	require.ErrorIs(t, runEvent(t, inst, trashEvent("event-1"), &fakePublisher{errs: []error{down}}), down)
	// The stack stops here: no more try of the job.
	retries := laterRetries(t, inst)
	require.Len(t, retries, 1)
	require.Equal(t, "event-1", retries[0].ID)
	require.Equal(t, 1, retries[0].Retries)
	require.False(t, retries[0].FailingSince.IsZero())

	// The trigger fires, the broker is back: sent once, with the same ID.
	up := &fakePublisher{}
	require.NoError(t, runEvent(t, inst, retries[0], up))
	require.Len(t, up.requests, 1)
	require.Equal(t, "event-1", up.requests[0].Payload.(rabbitmq.CloudEvent).ID)
}

// The trigger fires through the scheduler and pushes the job of the event.
func TestTheLaterRetryFiresThroughTheScheduler(t *testing.T) {
	inst := retryInstance(t)
	firstLaterRetry = time.Second
	t.Cleanup(func() { firstLaterRetry = 5 * time.Minute })
	require.Error(t, runEvent(t, inst, trashEvent("event-2"), &fakePublisher{errs: []error{errors.New("broker down")}}))
	require.Len(t, laterRetries(t, inst), 1)

	require.Eventually(t, func() bool {
		jobs, err := job.GetAllJobs(inst)
		if err != nil {
			return false
		}
		for _, j := range jobs {
			var msg eventMessage
			if j.WorkerType == WorkerEvents && json.Unmarshal(j.Message, &msg) == nil && msg.ID == "event-2" && msg.Retries == 1 {
				return true
			}
		}
		return false
	}, 15*time.Second, 200*time.Millisecond, "the trigger pushes the job of the event")
	require.Empty(t, laterRetries(t, inst), "a fired trigger is gone")
}

// Sent after a failure: the trigger of the first failure goes, found by its
// ID.
func TestASentEventDropsItsLaterRetry(t *testing.T) {
	inst := retryInstance(t)
	first := trashEvent("event-3")
	require.Error(t, runEvent(t, inst, first, &fakePublisher{errs: []error{errors.New("broker down")}}))
	_, err := job.System().GetTrigger(inst, laterRetryID("event-3", 1))
	require.NoError(t, err)
	require.NoError(t, dropLaterRetry(inst, first))
	require.Empty(t, laterRetries(t, inst))
	// Already gone, or fired: nothing to drop.
	require.NoError(t, dropLaterRetry(inst, first))
}

// A first try run twice stores its retry once.
func TestAFirstTryRunTwiceStoresOneRetry(t *testing.T) {
	inst := retryInstance(t)
	for range 2 {
		require.Error(t, runEvent(t, inst, trashEvent("event-twice"), &fakePublisher{errs: []error{errors.New("broker down")}}))
	}
	require.Len(t, laterRetries(t, inst), 1)
}

func TestAnEventIsGivenUpAfterADayOfFailures(t *testing.T) {
	inst := retryInstance(t)
	old := trashEvent("event-4")
	old.Retries, old.FailingSince = 30, time.Now().Add(-25*time.Hour).UTC()
	require.Error(t, runEvent(t, inst, old, &fakePublisher{errs: []error{errors.New("broker down")}}))
	// No queue bound: no retry helps, now or later.
	require.Error(t, runEvent(t, inst, trashEvent("event-5"), &fakePublisher{errs: []error{rabbitmq.ErrPublishReturned}}))
	require.Empty(t, laterRetries(t, inst))
}

func TestTheDelayOfTheLaterRetries(t *testing.T) {
	for retries, want := range map[int]time.Duration{0: 5 * time.Minute, 1: 10 * time.Minute, 2: 15 * time.Minute, 20: 15 * time.Minute} {
		require.Equal(t, want, laterRetryDelay(retries), "after %d retries", retries)
	}
}

// The stored retry fires one try, after the delay of the schedule.
func TestALaterRetryIsOneTryAfterItsDelay(t *testing.T) {
	inst := retryInstance(t)
	require.Error(t, runEvent(t, inst, trashEvent("event-delay"), &fakePublisher{errs: []error{errors.New("broker down")}}))
	triggers, err := job.System().GetAllTriggers(inst)
	require.NoError(t, err)
	var found int
	for _, trigger := range triggers {
		infos := trigger.Infos()
		if infos.WorkerType != WorkerEvents {
			continue
		}
		found++
		require.Equal(t, "5m0s", infos.Arguments)
		require.NotNil(t, infos.Options)
		require.Equal(t, 1, infos.Options.MaxExecCount)
	}
	require.Equal(t, 1, found)
}

// A stop of the stack cancels the job: the event is kept for later, not
// dropped as one no retry would help.
func TestAnEventCancelledByAStopIsKeptForLater(t *testing.T) {
	inst := retryInstance(t)
	require.Error(t, runEvent(t, inst, trashEvent("event-stop"), &fakePublisher{errs: []error{context.Canceled}}))
	retries := laterRetries(t, inst)
	require.Len(t, retries, 1)
	require.Equal(t, "event-stop", retries[0].ID)
}
