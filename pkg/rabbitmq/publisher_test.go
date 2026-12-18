package rabbitmq

import (
	"context"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/require"
)

func TestWaitForPublishResultIgnoresClosedReturnChannel(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	confirms := make(chan amqp.Confirmation, 1)
	confirms <- amqp.Confirmation{Ack: true}

	returns := make(chan amqp.Return)
	close(returns)

	err := waitForPublishResult(ctx, ExchangeAuth, RoutingKeyUserDeletionRequested, confirms, returns)
	require.NoError(t, err)
}

func TestWaitForPublishResultPrefersBufferedReturnToConfirm(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		closed bool
		ack    bool
	}{
		{name: "ack", ack: true},
		{name: "nack"},
		{name: "closed", closed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			confirms := make(chan amqp.Confirmation, 1)
			if tc.closed {
				close(confirms)
			} else {
				confirms <- amqp.Confirmation{Ack: tc.ack}
			}
			returns := make(chan amqp.Return, 1)
			returns <- amqp.Return{ReplyCode: 312, ReplyText: "NO_ROUTE"}
			close(returns)

			err := waitForPublishResult(ctx, ExchangeAuth, RoutingKeyUserDeletionRequested, confirms, returns)
			require.ErrorIs(t, err, ErrPublishReturned)
			var returned *PublishReturnedError
			require.ErrorAs(t, err, &returned)
			require.Equal(t, uint16(312), returned.ReplyCode)
			require.Equal(t, "NO_ROUTE", returned.ReplyText)
		})
	}
}

func TestWaitForPublishResultKeepsBufferedReturnAtDeadline(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	returns := make(chan amqp.Return, 1)
	returns <- amqp.Return{ReplyCode: 312, ReplyText: "NO_ROUTE"}
	confirms := make(chan amqp.Confirmation)

	err := waitForPublishResult(ctx, ExchangeAuth, RoutingKeyUserDeletionRequested, confirms, returns)
	require.ErrorIs(t, err, ErrPublishReturned)
	var returned *PublishReturnedError
	require.ErrorAs(t, err, &returned)
	require.Equal(t, uint16(312), returned.ReplyCode)
	require.Equal(t, "NO_ROUTE", returned.ReplyText)
	require.Equal(t, ExchangeAuth, returned.Exchange)
	require.Equal(t, RoutingKeyUserDeletionRequested, returned.RoutingKey)

	err = waitForPublishResult(ctx, ExchangeAuth, RoutingKeyUserDeletionRequested, confirms, returns)
	require.ErrorIs(t, err, context.DeadlineExceeded, "no return and no confirm leaves an unknown outcome")
}

func TestPublishRequestRoutingKey(t *testing.T) {
	t.Parallel()

	req := PublishRequest{Exchange: ExchangeAuth, Payload: struct{}{}}
	require.Error(t, validatePublishRequest(req))
	req.Fanout = true
	require.NoError(t, validatePublishRequest(req))
}
