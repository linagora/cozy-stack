package pointer

import (
	"context"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/tests/testutils"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/assert"
	"testing"
)

func TestDescribe(t *testing.T) {
	h := NewHandler(nil)
	err := h.Handle(context.Background(), amqp.Delivery{RoutingKey: RoutingKeyDescribe, Body: []byte(`{"instance":""}`)})
	assert.ErrorIs(t, err, rabbitmq.ErrMalformed)
	if testing.Short() {
		return
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	// A drive the instance does not have publishes nothing, and is not retried
	assert.NoError(t, h.Handle(context.Background(), amqp.Delivery{RoutingKey: RoutingKeyDescribe, Body: mustJSON(t, map[string]any{"instance": inst.Domain, "sharing_id": "nope"})}))
}
