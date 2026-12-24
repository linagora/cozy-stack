package pointer

import (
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

func runEvent(t *testing.T, inst *instance.Instance, msg eventMessage, pub *fakePublisher) error {
	t.Helper()
	raw, err := job.NewMessage(&msg)
	require.NoError(t, err)
	ctx, cancel := job.NewTaskContext(WorkerEvents+"/0", &job.Job{JobID: "job", Domain: inst.Domain, Message: raw}, inst)
	defer cancel()
	// A context made out of the job system is on its last attempt.
	ctx.Publisher = pub
	return workEvent(ctx)
}

// A broker away for longer than the retries of the job: the event is pushed
// again later, durably, with its ID; once the broker is back, it is sent once.
func TestAnEventOutlivesAnOutageOfTheBroker(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	msg := eventMessage{ID: "event-1", Type: rabbitmq.RoutingKeyDriveFileTrashed,
		Data: fileData{ID: "f1", Name: "Plan.docs-note", Metadata: map[string]string{"externalId": "doc"}, By: byOwner, UpdatedAt: time.Now().UTC()}}

	down := errors.New("broker down")
	require.ErrorIs(t, runEvent(t, inst, msg, &fakePublisher{errs: []error{down}}), down)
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
	require.Len(t, laterRetries(t, inst), 1, "no new retry")
}

func TestAnEventIsGivenUpAfterADayOfFailures(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	old := eventMessage{ID: "event-2", Type: rabbitmq.RoutingKeyDriveFileTrashed, Retries: 30,
		FailingSince: time.Now().Add(-25 * time.Hour).UTC(), Data: fileData{ID: "f2", UpdatedAt: time.Now().UTC()}}
	require.Error(t, runEvent(t, inst, old, &fakePublisher{errs: []error{errors.New("broker down")}}))
	// No queue bound: no retry helps, now or later.
	unbound := eventMessage{ID: "event-3", Type: rabbitmq.RoutingKeyDriveFileTrashed, Data: fileData{ID: "f3", UpdatedAt: time.Now().UTC()}}
	require.Error(t, runEvent(t, inst, unbound, &fakePublisher{errs: []error{rabbitmq.ErrPublishReturned}}))
	require.Empty(t, laterRetries(t, inst))
}

func TestTheDelayOfTheLaterRetries(t *testing.T) {
	for retries, want := range map[int]time.Duration{0: 5 * time.Minute, 1: 10 * time.Minute, 3: 40 * time.Minute, 4: time.Hour, 20: time.Hour} {
		require.Equal(t, want, min(firstLaterRetry<<min(retries, 8), lastLaterRetry), "after %d retries", retries)
	}
}
