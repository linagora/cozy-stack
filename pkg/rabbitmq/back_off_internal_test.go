package rabbitmq

import (
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/require"
)

func TestBackOffDelay(t *testing.T) {
	for headers, want := range map[*amqp.Table]time.Duration{
		{}:                                  time.Second,
		{"x-delivery-count": int64(1)}:      2 * time.Second,
		{"x-delivery-count": int32(3)}:      8 * time.Second,
		{"x-delivery-count": int64(9)}:      16 * time.Second,
		{"x-delivery-count": "not a count"}: time.Second,
	} {
		require.Equal(t, want, backOffDelay(amqp.Delivery{Headers: *headers}))
	}
}
