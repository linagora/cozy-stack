package pointer

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/tests/testutils"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/require"
)

// TestPointerCommandsThroughTheBroker publishes on RabbitMQ the batch the Docs
// side service sends when it brings two people of a document in step (its
// reconcile, captured from its code at 508d2ce), with the queue configured as
// in cozy.example.yaml.
func TestPointerCommandsThroughTheBroker(t *testing.T) {
	alice := pointerInstance(t)
	bob := testutils.NewSetup(t, t.Name()+"bob").GetTestInstance()
	installPointerApp(t, bob, "docsng", docsMime)

	const dlqName = "stack.dead.letter.drive.pointers"
	exchange := config.RabbitExchange{
		Name: rabbitmq.ExchangeDrive, Kind: "topic", Durable: true, DeclareExchange: true,
		Queues: []config.RabbitQueue{{
			Name: Queue, Declare: true, DeclareDLX: true, DeclareDLQ: true,
			DLXName: "stack.drive.dlx", DLQName: dlqName, DLRoutingKey: "drive.pointers.dead",
			Prefetch: 8, DeliveryLimit: 5, Bindings: []string{RoutingKeyBatch},
		}},
	}
	svc := new(rabbitmq.RabbitMQService)
	conf := config.GetConfig()
	conf.PointerCommands = false // as by default
	require.Empty(t, svc.BuildExchangeSpecs([]config.RabbitExchange{exchange})[0].Queues, "off by default")
	conf.PointerCommands = true
	// The user of the fixture: the broker checks the user-id of a message against it.
	conf.PointerSenders = []config.PointerSender{{User: "guest", App: "docs-side-service", Mimes: []string{docsMime}}}
	t.Cleanup(func() { conf.PointerCommands, conf.PointerSenders = false, nil })
	specs := svc.BuildExchangeSpecs([]config.RabbitExchange{exchange})
	require.Len(t, specs[0].Queues, 1)

	MQ := testutils.StartRabbitMQ(t, false, false)
	defer MQ.Stop(context.Background(), 30*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	connection, err := rabbitmq.BuildConnection(config.RabbitMQNode{Enabled: true, URL: MQ.AMQPURL})
	require.NoError(t, err)
	mgr, err := rabbitmq.NewRabbitMQManager(connection, specs).Start(ctx)
	require.NoError(t, err)
	defer mgr.Shutdown(ctx)
	require.NoError(t, mgr.WaitReady(ctx))
	_, ch := testutils.CreateRabbitConnection(t, MQ)
	defer ch.Close()
	publish := func(key, userID string, body []byte) {
		t.Helper()
		require.NoError(t, ch.PublishWithContext(ctx, rabbitmq.ExchangeDrive, key, false, false,
			amqp.Publishing{DeliveryMode: amqp.Persistent, ContentType: "application/json", UserId: userID, Body: body}))
	}

	raw, err := os.ReadFile("testdata/side-service-ensure.json")
	require.NoError(t, err)
	body := strings.NewReplacer("alice.localhost", alice.Domain, "bob.localhost", bob.Domain).Replace(string(raw))
	publish(RoutingKeyBatch, "guest", []byte(body))
	testutils.WaitForOrFail(t, 20*time.Second, func() bool {
		return len(pointersOf(t, alice, "doc-1")) == 1 && len(pointersOf(t, bob, "doc-1")) == 1
	})
	require.Equal(t, "owner", pointersOf(t, alice, "doc-1")[0].Pointer.Role)
	require.Equal(t, "editor", pointersOf(t, bob, "doc-1")[0].Pointer.Role)

	// A command this consumer does not apply yet waits in the dead letters.
	refused := strings.Replace(body, `"role": "owner",`, `"role": "owner", "scope": "drive",`, 1)
	publish(RoutingKeyBatch, "guest", []byte(refused))
	dead, ok := testutils.GetOneFromQueue(t, MQ, dlqName, 30*time.Second)
	require.True(t, ok)
	require.Equal(t, refused, string(dead.Body))
	require.Equal(t, "guest", dead.UserId, "the dead letter keeps its sender, for a replay")

	// Without a user-id, nothing tells who sent it.
	anonymous := strings.ReplaceAll(body, "doc-1", "doc-2")
	publish(RoutingKeyBatch, "", []byte(anonymous))
	dead, ok = testutils.GetOneFromQueue(t, MQ, dlqName, 30*time.Second)
	require.True(t, ok)
	require.Equal(t, anonymous, string(dead.Body))
	require.Empty(t, pointersOf(t, alice, "doc-2"))
	require.Len(t, pointersOf(t, alice, "doc-1"), 1)

	// The broker refuses a user-id that is not the user of the connection.
	_, forging := testutils.CreateRabbitConnection(t, MQ)
	closed := forging.NotifyClose(make(chan *amqp.Error, 1))
	require.NoError(t, forging.PublishWithContext(ctx, rabbitmq.ExchangeDrive, RoutingKeyBatch, false, false,
		amqp.Publishing{ContentType: "application/json", UserId: "twake-docs", Body: []byte(body)}))
	select {
	case err := <-closed:
		require.NotNil(t, err)
		require.Equal(t, amqp.PreconditionFailed, err.Code)
	case <-time.After(10 * time.Second):
		t.Fatal("the broker took a forged user-id")
	}
}
