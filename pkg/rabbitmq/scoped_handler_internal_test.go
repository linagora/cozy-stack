package rabbitmq

import (
	"context"
	"testing"

	"github.com/cozy/cozy-stack/pkg/config/config"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/require"
)

type scopedHandler struct{ scope ConsumerScope }

func (scopedHandler) Handle(context.Context, amqp.Delivery) error { return nil }

func TestConsumerScopePerNode(t *testing.T) {
	const queue = "test.scope"
	RegisterScopedHandler(queue, func(s ConsumerScope) Handler { return scopedHandler{s} })
	t.Cleanup(func() { delete(registeredHandlers, queue) })
	cfg := config.RabbitMQ{
		Nodes: map[string]config.RabbitMQNode{
			"one": {Enabled: true, PersonalEnsure: config.PersonalEnsure{Enabled: true, Domain: "one.test"}},
			"two": {Enabled: true},
		},
		Exchanges: []config.RabbitExchange{{Name: "drive", Kind: "topic", Queues: []config.RabbitQueue{{Name: queue, Bindings: []string{"key"}}}}},
	}
	svc, err := NewService(cfg)
	require.NoError(t, err)
	for name, node := range cfg.Nodes {
		manager := svc.Managers[name]
		require.NotNil(t, manager)
		require.Len(t, manager.exchanges, 1)
		require.Len(t, manager.exchanges[0].Queues, 1)
		actual := manager.exchanges[0].Queues[0].Handler.(scopedHandler)
		require.Equal(t, ConsumerScope{ContextName: name, Exchange: "drive", Bindings: []string{"key"}, PersonalEnsure: node.PersonalEnsure}, actual.scope)
	}
}
