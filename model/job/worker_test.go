package job_test

import (
	"context"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/messaging"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type taskContextPublisher struct {
	requests []messaging.PublishRequest
}

func (p *taskContextPublisher) Publish(_ context.Context, req messaging.PublishRequest) error {
	p.requests = append(p.requests, req)
	return nil
}

func TestTaskContextPublisher(t *testing.T) {
	j := &job.Job{JobID: "publisher-test", Domain: "cozy.localhost"}
	ctx, cancel := job.NewTaskContext("worker", j, nil)
	defer cancel()
	assert.Nil(t, ctx.Publisher)

	pub := new(taskContextPublisher)
	ctx.Publisher = pub
	timed, cancelTimeout := ctx.WithTimeout(time.Second)
	defer cancelTimeout()
	require.Same(t, pub, timed.Publisher)
	withCookie := timed.WithCookie("cookie")
	require.Same(t, pub, withCookie.Publisher)

	req := messaging.PublishRequest{Exchange: "activity", RoutingKey: "test.ready", Payload: "ready"}
	require.NoError(t, withCookie.Publisher.Publish(withCookie, req))
	assert.Equal(t, []messaging.PublishRequest{req}, pub.requests)
}

func TestDriveUsageRunsPastTheTOSDeadline(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance(&lifecycle.Options{TOSLatest: "2.0.0-20200101"})
	notSigned, deadline := inst.CheckTOSNotSignedAndDeadline()
	require.True(t, notSigned)
	require.Equal(t, instance.TOSBlocked, deadline)

	ran := make(chan struct{}, 1)
	broker := job.NewMemBroker()
	require.NoError(t, broker.StartWorkers(job.WorkersList{{
		WorkerType:  "drive-usage",
		Concurrency: 1,
		WorkerFunc: func(*job.TaskContext) error {
			ran <- struct{}{}
			return nil
		},
	}}))
	t.Cleanup(func() { _ = broker.ShutdownWorkers(context.Background()) })
	_, err := broker.PushJob(inst, &job.JobRequest{WorkerType: "drive-usage"})
	require.NoError(t, err)

	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("the drive-usage job did not run")
	}
}
