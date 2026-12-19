package rabbitmq_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/tests/testutils"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/require"
)

func TestDriveEventRejectsUnauthorizedOrganization(t *testing.T) {
	svc := &rabbitmq.RabbitMQService{Managers: map[string]*rabbitmq.RabbitMQManager{"twake": {}, "default": {}}}
	for _, tc := range []struct {
		name, instOrg, grantOrg, eventOrg string
		want                              error
	}{
		{"no organization", "", "", "", rabbitmq.ErrDriveEventNotAuthorized},
		{"queue too long", strings.Repeat("a", 219), strings.Repeat("a", 219), "", rabbitmq.ErrInvalidDriveEvent},
		{"wrong grant", "alpha", "beta", "beta", rabbitmq.ErrDriveEventNotAuthorized},
		{"wrong envelope", "alpha", "alpha", "beta", rabbitmq.ErrDriveEventNotAuthorized},
		{"missing grant", "alpha", "", "", rabbitmq.ErrDriveEventNotAuthorized},
		{"missing inst org", "", "alpha", "alpha", rabbitmq.ErrDriveEventNotAuthorized},
		{"invalid queue suffix", "a.#", "a.#", "", rabbitmq.ErrInvalidDriveEvent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := &instance.Instance{OrgID: tc.instOrg, ContextName: "twake"}
			event := rabbitmq.CloudEvent{ID: "change-42", Type: "test.change", TwakeOrg: tc.eventOrg}
			require.ErrorIs(t, svc.PublishDriveEventToDocs(t.Context(), inst, tc.grantOrg, event), tc.want)
		})
	}
}

func TestDriveEventRejectsInvalidOrUnconfiguredDelivery(t *testing.T) {
	svc := &rabbitmq.RabbitMQService{Managers: map[string]*rabbitmq.RabbitMQManager{"twake": {}, "default": {}}}
	inst := &instance.Instance{OrgID: "alpha", ContextName: "twake"}
	event := rabbitmq.CloudEvent{Type: "test.change"}
	require.ErrorIs(t, svc.PublishDriveEventToDocs(t.Context(), inst, "alpha", event), rabbitmq.ErrInvalidDriveEvent)
	require.ErrorIs(t, svc.PublishDriveEventToDocs(t.Context(), nil, "alpha", event), rabbitmq.ErrDriveEventNotAuthorized)
	for _, invalid := range []rabbitmq.CloudEvent{{ID: "  ", Type: "test.change"}, {ID: "\xff", Type: "test.change"}, {ID: "change-42", Type: " "}} {
		require.ErrorIs(t, svc.PublishDriveEventToDocs(t.Context(), inst, "alpha", invalid), rabbitmq.ErrInvalidDriveEvent)
	}
	event.ID = strings.Repeat("a", 256)
	require.ErrorIs(t, svc.PublishDriveEventToDocs(t.Context(), inst, "alpha", event), rabbitmq.ErrInvalidDriveEvent)
	event.ID = "change-42"
	event.Data = make(chan int)
	require.ErrorIs(t, svc.PublishDriveEventToDocs(t.Context(), inst, "alpha", event), rabbitmq.ErrInvalidDriveEvent)
	event.Data = nil
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, svc.PublishDriveEventToDocs(ctx, inst, "alpha", event), context.Canceled)
	inst.ContextName = "unknown"
	require.ErrorIs(t, svc.PublishDriveEventToDocs(t.Context(), inst, "alpha", event), rabbitmq.ErrManagerNotFound)
}

func TestDriveEventBrokerUnavailable(t *testing.T) {
	inst := &instance.Instance{OrgID: "alpha", ContextName: "twake"}
	manager := rabbitmq.NewRabbitMQManager(rabbitmq.NewRabbitMQConnection("amqp://guest:guest@127.0.0.1:0/"), nil)
	svc := &rabbitmq.RabbitMQService{Managers: map[string]*rabbitmq.RabbitMQManager{"twake": manager}}
	event := rabbitmq.CloudEvent{ID: "change-42", Type: "test.change"}
	require.EqualError(t, svc.PublishDriveEventToDocs(t.Context(), inst, "alpha", event), rabbitmq.ErrDriveEventTransport.Error())
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	require.Equal(t, context.DeadlineExceeded, svc.PublishDriveEventToDocs(ctx, inst, "alpha", event))
}

func TestDriveEventDelivery(t *testing.T) {
	if testing.Short() {
		t.Skip("requires RabbitMQ")
	}
	node := testutils.StartRabbitMQ(t, false, false)
	conn, ch := testutils.CreateRabbitConnection(t, node)
	defer conn.Close()
	const queue = "twake-docs-side-service.drive-events.alpha"
	const other = "twake-docs-side-service.drive-events.beta"
	_, err := ch.QueueDeclare(other, false, false, false, false, nil)
	require.NoError(t, err)

	inst := &instance.Instance{Domain: "owner.example.test", OrgID: "alpha", ContextName: "twake"}
	connection := rabbitmq.NewRabbitMQConnection(node.AMQPURL)
	defer connection.Close()
	manager := rabbitmq.NewRabbitMQManager(connection, nil)
	svc := &rabbitmq.RabbitMQService{Managers: map[string]*rabbitmq.RabbitMQManager{"twake": manager}}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	event := rabbitmq.CloudEvent{
		ID: "change-42", Type: "test.change", Time: time.Unix(42, 0).UTC(),
		Data: map[string]string{"fileId": "file-1"},
	}

	// A missing queue must be visible to the caller, even with a broker confirm.
	require.EqualError(t, svc.PublishDriveEventToDocs(ctx, inst, "alpha", event), rabbitmq.ErrPublishReturned.Error())
	_, err = ch.QueueDeclare(queue, false, false, false, false, nil)
	require.NoError(t, err)
	inst.ContextName = ""
	require.ErrorIs(t, svc.PublishDriveEventToDocs(ctx, inst, "alpha", event), rabbitmq.ErrManagerNotFound)
	svc.Managers = map[string]*rabbitmq.RabbitMQManager{"default": manager}
	for range 2 {
		require.NoError(t, svc.PublishDriveEventToDocs(ctx, inst, "alpha", event))
		msg, ok, err := ch.Get(queue, true)
		require.NoError(t, err)
		require.True(t, ok)
		require.Empty(t, msg.Exchange)
		require.Equal(t, queue, msg.RoutingKey)
		require.Equal(t, event.ID, msg.MessageId)
		require.Equal(t, amqp.Persistent, msg.DeliveryMode)
		require.Equal(t, "application/json", msg.ContentType)
		var received rabbitmq.CloudEvent
		require.NoError(t, json.Unmarshal(msg.Body, &received))
		require.Equal(t, "alpha", received.TwakeOrg)
		require.Equal(t, "twake://drive", received.Source)
		require.Equal(t, "1.0", received.SpecVersion)
		require.Equal(t, event.ID, received.ID)
		require.Equal(t, event.Type, received.Type)
		require.Equal(t, map[string]any{"fileId": "file-1"}, received.Data)
		var payload map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(msg.Body, &payload))
		require.NotContains(t, payload, "twakeactor")
	}
	_, ok, err := ch.Get(other, true)
	require.NoError(t, err)
	require.False(t, ok)
}
