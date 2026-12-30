package rabbitmq

import (
	"context"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

// BackOff waits before a failed message goes back to the queue, longer at
// each delivery, so that a change that waits for another one does not use up
// the delivery limit at once: 1, 2, 4, 8 then 16 s. The wait holds the other
// messages of the queue.
func BackOff(ctx context.Context, d amqp.Delivery) {
	select {
	case <-ctx.Done():
	case <-time.After(backOffDelay(d)):
	}
}

// backOffDelay reads the count of the previous deliveries that a quorum queue
// sets, whatever integer type the broker gives it.
func backOffDelay(d amqp.Delivery) time.Duration {
	var count int64
	switch n := d.Headers["x-delivery-count"].(type) {
	case int64:
		count = n
	case int32:
		count = int64(n)
	case int:
		count = int64(n)
	}
	return time.Second << min(max(count, 0), 4)
}
