package driveevent

import (
	"context"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const ownerUUID = "6208ad54-5683-1041-8c8f-c9e6dccfd4ac"

type fakePublisher struct {
	requests []rabbitmq.PublishRequest
	err      error
}

func (p *fakePublisher) Publish(_ context.Context, req rabbitmq.PublishRequest) error {
	p.requests = append(p.requests, req)
	return p.err
}

type pushed struct {
	messages []*EventMessage
}

// pushTo keeps the jobs the test pushes, and fails them with err.
func pushTo(t *testing.T, err error) *pushed {
	t.Helper()
	p := &pushed{}
	previous := pushEvent
	pushEvent = func(_ *instance.Instance, msg *EventMessage) error {
		p.messages = append(p.messages, msg)
		return err
	}
	t.Cleanup(func() { pushEvent = previous })
	return p
}

func fileEventsContext(t *testing.T, on bool) {
	t.Helper()
	contexts := config.GetConfig().Contexts
	t.Cleanup(func() { config.GetConfig().Contexts = contexts })
	config.GetConfig().Contexts = map[string]interface{}{
		config.DefaultInstanceContext: map[string]interface{}{
			"drive_activity": map[string]interface{}{"file_events": on},
		},
	}
}

func owner() *instance.Instance {
	return &instance.Instance{
		Domain:      "alice.twake.local",
		OrgID:       "acme",
		ContextName: config.DefaultInstanceContext,
		OIDCUUID:    ownerUUID,
	}
}

func onlyMessage(t *testing.T, p *pushed, eventType string) *EventMessage {
	t.Helper()
	require.Len(t, p.messages, 1)
	msg := p.messages[0]
	assert.Equal(t, eventType, msg.Event.Type)
	assert.Equal(t, "acme", msg.Event.TwakeOrg)
	assert.Equal(t, []Recipient{{UUID: ownerUUID, Reason: "owner"}}, msg.Data.Recipients)
	return msg
}

var invoice = &vfs.FileDoc{
	DocID:     "file-1",
	DocRev:    "2-abc",
	DirID:     "dir-1",
	DocName:   "invoice.pdf",
	CreatedAt: time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC),
	UpdatedAt: time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC),
}

var invoiceObject = Object{
	Type:      "file",
	ID:        "file-1",
	Title:     "invoice.pdf",
	Folder:    &Reference{ID: "dir-1"},
	Container: Container{Kind: "drive", ID: "alice.twake.local"},
}

func TestFileCreated(t *testing.T) {
	config.UseTestFile(t)

	t.Run("IsOffByDefault", func(t *testing.T) {
		p := pushTo(t, nil)
		FileCreated(owner(), invoice, true)
		assert.Empty(t, p.messages)
	})

	t.Run("PublishesTheFileForItsOwner", func(t *testing.T) {
		fileEventsContext(t, true)
		p := pushTo(t, nil)
		FileCreated(owner(), invoice, true)
		msg := onlyMessage(t, p, rabbitmq.RoutingKeyDriveFileCreated)
		assert.Equal(t, "file-1", msg.Event.ID)
		assert.Equal(t, ownerUUID, msg.Event.TwakeActorID)
		assert.WithinDuration(t, time.Now(), msg.Event.Time, time.Minute)
		assert.Equal(t, invoiceObject, msg.Data.Object)
	})

	t.Run("NamesNoActorWhenTheOwnerDidNotCreateItInPerson", func(t *testing.T) {
		fileEventsContext(t, true)
		p := pushTo(t, nil)
		FileCreated(owner(), invoice, false)
		msg := onlyMessage(t, p, rabbitmq.RoutingKeyDriveFileCreated)
		assert.Empty(t, msg.Event.TwakeActorID)
	})

	t.Run("PublishesNothingUntilTheUUIDOfTheOwnerIsKnown", func(t *testing.T) {
		fileEventsContext(t, true)
		p := pushTo(t, nil)
		inst := owner()
		inst.OIDCUUID = ""
		FileCreated(inst, invoice, true)
		assert.Empty(t, p.messages)
	})

	t.Run("OnlyLogsAFailedPush", func(t *testing.T) {
		fileEventsContext(t, true)
		p := pushTo(t, assert.AnError)
		FileCreated(owner(), invoice, true)
		assert.Len(t, p.messages, 1)
	})
}

func TestPushEvent(t *testing.T) {
	config.UseTestFile(t)
	// Without RabbitMQ, no job: the job system is not even started here.
	require.False(t, config.GetConfig().RabbitMQ.Enabled)
	assert.NoError(t, pushEvent(owner(), &EventMessage{}))
}

func TestPublishMessage(t *testing.T) {
	config.UseTestFile(t)
	ctx := context.Background()
	fileEventsContext(t, true)
	p := pushTo(t, nil)
	FileCreated(owner(), invoice, true)
	require.Len(t, p.messages, 1)
	msg := p.messages[0]

	t.Run("PublishesTheEventOnTheActivityExchange", func(t *testing.T) {
		pub := &fakePublisher{}
		require.NoError(t, publishMessage(ctx, pub, owner(), msg))
		require.Len(t, pub.requests, 1)
		req := pub.requests[0]
		assert.Equal(t, rabbitmq.ExchangeActivity, req.Exchange)
		assert.Equal(t, rabbitmq.RoutingKeyDriveFileCreated, req.RoutingKey)
		assert.Equal(t, config.DefaultInstanceContext, req.ContextName)
		event := req.Payload.(rabbitmq.CloudEvent)
		assert.Equal(t, "file-1", req.MessageID)
		assert.Equal(t, "twake://drive", event.Source)
		assert.Equal(t, ownerUUID, event.TwakeActorID)
		assert.Equal(t, msg.Data, event.Data)
	})

	t.Run("FailsSoThatTheJobIsTriedAgain", func(t *testing.T) {
		pub := &fakePublisher{err: assert.AnError}
		assert.ErrorIs(t, publishMessage(ctx, pub, owner(), msg), assert.AnError)
	})

	t.Run("DoesNothingWithoutPublisher", func(t *testing.T) {
		assert.NoError(t, publishMessage(ctx, nil, owner(), msg))
	})
}

// withoutRedis makes the test run as on a Stack without Redis.
func withoutRedis(t *testing.T) {
	t.Helper()
	previous := config.GetConfig().SessionStorage
	config.GetConfig().SessionStorage = nil
	t.Cleanup(func() { config.GetConfig().SessionStorage = previous })
}

func TestFileUpdated(t *testing.T) {
	config.UseTestFile(t)
	fileEventsContext(t, true)
	withoutRedis(t)
	before := &vfs.FileDoc{DocID: "file-1", MD5Sum: []byte{1}}
	after := *invoice
	after.MD5Sum = []byte{2}

	t.Run("IsPublishedAtOnceWithoutRedis", func(t *testing.T) {
		p := pushTo(t, nil)
		FileUpdated(owner(), before, &after, false)
		msg := onlyMessage(t, p, rabbitmq.RoutingKeyDriveFileUpdated)
		assert.Equal(t, "file-1/updated/2-abc", msg.Event.ID)
		assert.Empty(t, msg.Event.TwakeActorID)
		assert.WithinDuration(t, time.Now(), msg.Event.Time, time.Minute)
		assert.Equal(t, invoiceObject, msg.Data.Object)
	})

	t.Run("IgnoresTheSameContentAgain", func(t *testing.T) {
		p := pushTo(t, nil)
		same := after
		FileUpdated(owner(), &same, &after, true)
		assert.Empty(t, p.messages)
	})
}

func TestFileDeleted(t *testing.T) {
	config.UseTestFile(t)
	fileEventsContext(t, true)
	p := pushTo(t, nil)
	FileDeleted(owner(), invoice, true)
	msg := onlyMessage(t, p, rabbitmq.RoutingKeyDriveFileDeleted)
	assert.Equal(t, "file-1/deleted/2-abc", msg.Event.ID)
	assert.Equal(t, ownerUUID, msg.Event.TwakeActorID)
	assert.WithinDuration(t, time.Now(), msg.Event.Time, time.Minute)
	// The folder the file was in, not the trash.
	assert.Equal(t, invoiceObject, msg.Data.Object)
}

func TestShareReceived(t *testing.T) {
	config.UseTestFile(t)
	// Even with the file events off.
	p := pushTo(t, nil)
	ShareReceived(owner(), "sharing-1", "Invoices", "shortcut-1")
	msg := onlyMessage(t, p, rabbitmq.RoutingKeyDriveShareReceived)
	assert.Equal(t, "sharing-1/received", msg.Event.ID)
	assert.Empty(t, msg.Event.TwakeActorID)
	assert.Equal(t, Object{
		Type:      "sharing",
		ID:        "sharing-1",
		Title:     "Invoices",
		Shortcut:  &Reference{ID: "shortcut-1"},
		Container: Container{Kind: "drive", ID: "alice.twake.local"},
	}, msg.Data.Object)
}
