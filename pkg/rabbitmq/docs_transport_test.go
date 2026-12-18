package rabbitmq_test

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/tests/testutils"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/require"
)

const (
	docsTimeoutTestOrg   = "timeout-test"
	docsTimeoutTestQueue = "twake-docs-side-service.drive-events." + docsTimeoutTestOrg
	docsRejectTestOrg    = "timeout-reject"
	docsRejectTestQueue  = "twake-docs-side-service.drive-events." + docsRejectTestOrg
)

func publishThroughDocsTestBroker(ctx context.Context, endpoint, org string, tlsConfig *tls.Config) error {
	connection := rabbitmq.NewRabbitMQConnection(endpoint)
	connection.TLSConfig = tlsConfig
	manager := rabbitmq.NewRabbitMQManager(connection, nil)
	svc := &rabbitmq.RabbitMQService{Managers: map[string]*rabbitmq.RabbitMQManager{"default": manager}}
	return svc.PublishDriveEventToDocs(ctx, &instance.Instance{OrgID: org}, org,
		rabbitmq.CloudEvent{ID: "transport-1", Type: "test.change"})
}

func docsTestReceive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(8 * time.Second):
		t.Fatal("transport did not reach expected state")
		var zero T
		return zero
	}
}

func TestDocsTransportHandshake(t *testing.T) {
	for _, scheme := range []string{"amqp", "amqps"} {
		t.Run(scheme, func(t *testing.T) {
			ln := docsTestListener(t)
			hello := make(chan error, 1)
			closed := make(chan error, 1)
			go func() {
				conn, err := ln.Accept()
				if err != nil {
					hello <- err
					return
				}
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
				// Observe actual bytes of the protocol header or TLS ClientHello.
				_, err = io.ReadFull(conn, make([]byte, 8))
				hello <- err
				_, err = io.Copy(io.Discard, conn)
				closed <- err
			}()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			result := make(chan error, 1)
			go func() {
				result <- publishThroughDocsTestBroker(ctx, scheme+"://"+ln.Addr().String()+"/", docsTimeoutTestOrg, nil)
			}()
			require.NoError(t, docsTestReceive(t, hello))
			cancel()
			require.ErrorIs(t, docsTestReceive(t, result), context.Canceled)
			require.NoError(t, docsTestReceive(t, closed), "the stalled peer must see EOF, not a local test timeout")
		})
	}
}

func TestDocsTransportBrokerReplies(t *testing.T) {
	if testing.Short() {
		t.Skip("requires RabbitMQ")
	}
	node := testutils.StartRabbitMQ(t, false, false)
	conn, ch := testutils.CreateRabbitConnection(t, node)
	defer conn.Close()
	_, err := ch.QueueDeclare(docsTimeoutTestQueue, false, false, false, false, nil)
	require.NoError(t, err)

	// Let the real broker nack the publish without enqueueing it.
	_, err = ch.QueueDeclare(docsRejectTestQueue, false, false, false, false,
		amqp.Table{"x-max-length": int32(0), "x-overflow": "reject-publish"})
	require.NoError(t, err)

	purge := func(t *testing.T) {
		t.Helper()
		_, err := ch.QueuePurge(docsTimeoutTestQueue, false)
		require.NoError(t, err)
	}

	for _, tc := range []struct {
		name, org     string
		class, method uint16
		want          error
		delivered     bool
		callerTimeout bool
	}{
		{"connection-open", docsTimeoutTestOrg, 10, 41, context.DeadlineExceeded, false, true},
		{"channel-open", docsTimeoutTestOrg, 20, 11, context.DeadlineExceeded, false, true},
		{"confirm-select", docsTimeoutTestOrg, 85, 11, context.DeadlineExceeded, false, false},
		{"publish-ack", docsTimeoutTestOrg, 60, 80, context.DeadlineExceeded, true, true},
		{"publish-return-without-ack", "timeout-missing", 60, 80, rabbitmq.ErrPublishReturned, false, true},
		{"channel-close-after-ack", docsTimeoutTestOrg, 20, 41, nil, true, true},
		{"connection-close-after-ack", docsTimeoutTestOrg, 10, 51, nil, true, true},
		{"channel-close-after-return", "timeout-missing", 20, 41, rabbitmq.ErrPublishReturned, false, true},
		{"channel-close-after-nack", docsRejectTestOrg, 20, 41, rabbitmq.ErrPublishNacked, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			purge(t)
			ln := docsTestListener(t)
			withheld, closed := proxyDocsBroker(ln, node.MappedAMQP, tc.class, tc.method, false)
			ctx := t.Context()
			start := time.Now()
			if tc.callerTimeout {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, time.Second)
				defer cancel()
			}
			endpoint := "amqp://guest:guest@" + ln.Addr().String() + "/"
			if tc.name == "channel-close-after-ack" {
				// The private socket must survive its setup budget until the
				// longer publish/cleanup deadline cancels it.
				endpoint += "?connection_timeout=500"
			}
			result := make(chan error, 1)
			go func() {
				result <- publishThroughDocsTestBroker(ctx, endpoint, tc.org, nil)
			}()
			require.NoError(t, docsTestReceive(t, withheld), "must stall at the intended AMQP reply")
			got := docsTestReceive(t, result)
			if tc.want == nil {
				require.NoError(t, got, "cleanup failure must not discard the received ACK")
			} else {
				require.ErrorIs(t, got, tc.want)
			}
			require.NoError(t, docsTestReceive(t, closed), "the stalled peer must see EOF")
			if tc.callerTimeout {
				require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
				require.Less(t, time.Since(start), 3*time.Second, "must complete and close near the caller deadline, not at the fallback deadline")
			} else {
				elapsed := time.Since(start)
				require.GreaterOrEqual(t, elapsed, 5*time.Second)
				require.Less(t, elapsed, 6500*time.Millisecond, "must use the five-second fallback deadline")
			}
			queue := docsTimeoutTestQueue
			if tc.org == docsRejectTestOrg {
				queue = docsRejectTestQueue
			}
			msg, received, err := ch.Get(queue, true)
			require.NoError(t, err)
			require.Equal(t, tc.delivered, received)
			if received {
				require.Equal(t, "transport-1", msg.MessageId)
				_, received, err = ch.Get(queue, true)
				require.NoError(t, err)
				require.False(t, received, "must not retry a publish with an unknown outcome")
			}
		})
	}

	t.Run("URI timeout releases open after heartbeat setup before retry", func(t *testing.T) {
		purge(t)
		ln := docsTestListener(t)
		// Tune starts the client's heartbeater before the broker sends open-ok.
		withheld, firstClosed := proxyDocsBroker(ln, node.MappedAMQP, 10, 41, false)
		start := time.Now()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		result := make(chan error, 1)
		go func() {
			result <- publishThroughDocsTestBroker(ctx, "amqp://guest:guest@"+ln.Addr().String()+"/?connection_timeout=500", docsTimeoutTestOrg, nil)
		}()
		require.NoError(t, docsTestReceive(t, withheld), "the first handshake must reach connection.open-ok")
		require.NoError(t, docsTestReceive(t, firstClosed), "the first peer must see EOF")
		require.Less(t, time.Since(start), 3*time.Second, "setup must close before the fallback deadline")
		_, closed := proxyDocsBroker(ln, node.MappedAMQP, 0, 0, false)
		require.NoError(t, docsTestReceive(t, result))
		require.NoError(t, docsTestReceive(t, closed))
		msg, received, err := ch.Get(docsTimeoutTestQueue, true)
		require.NoError(t, err)
		require.True(t, received)
		require.Equal(t, "transport-1", msg.MessageId)
		_, received, err = ch.Get(docsTimeoutTestQueue, true)
		require.NoError(t, err)
		require.False(t, received)
	})

	t.Run("lost ACK with time left", func(t *testing.T) {
		purge(t)
		ln := docsTestListener(t)
		acked, _ := proxyDocsBroker(ln, node.MappedAMQP, 60, 80, true)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		result := make(chan error, 1)
		go func() {
			result <- publishThroughDocsTestBroker(ctx, "amqp://guest:guest@"+ln.Addr().String()+"/", docsTimeoutTestOrg, nil)
		}()
		require.NoError(t, docsTestReceive(t, acked))
		// If the caller retries, a second connection can reach the real broker
		// and get an ACK, so the public result and queue would both change.
		proxyDocsBroker(ln, node.MappedAMQP, 0, 0, false)
		require.Equal(t, rabbitmq.ErrDriveEventTransport, docsTestReceive(t, result))
		require.NoError(t, ctx.Err())
		msg, received, err := ch.Get(docsTimeoutTestQueue, true)
		require.NoError(t, err)
		require.True(t, received)
		require.Equal(t, "transport-1", msg.MessageId)
		_, received, err = ch.Get(docsTimeoutTestQueue, true)
		require.NoError(t, err)
		require.False(t, received)
	})

	t.Run("TLS peer verification", func(t *testing.T) {
		cert, err := tls.LoadX509KeyPair("testdata/server.crt", "testdata/server.key")
		require.NoError(t, err)
		serverTLS := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
		t.Run("trusted", func(t *testing.T) {
			purge(t)
			ln := tls.NewListener(docsTestListener(t), serverTLS)
			// No such method in AMQP: let every frame from the real broker through.
			_, closed := proxyDocsBroker(ln, node.MappedAMQP, 0, 0, false)
			require.NoError(t, publishThroughDocsTestBroker(t.Context(), "amqps://guest:guest@"+ln.Addr().String()+"/",
				docsTimeoutTestOrg, getTlsConfig(t)))
			require.NoError(t, docsTestReceive(t, closed))
			msg, ok, err := ch.Get(docsTimeoutTestQueue, true)
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, "transport-1", msg.MessageId)
		})
		t.Run("wrong name", func(t *testing.T) {
			ln := tls.NewListener(docsTestListener(t), serverTLS)
			peer := make(chan error, 3)
			go func() {
				for range 3 {
					conn, err := ln.Accept()
					if err != nil {
						peer <- err
						return
					}
					_ = conn.SetDeadline(time.Now().Add(8 * time.Second))
					err = conn.(*tls.Conn).Handshake()
					_ = conn.Close()
					peer <- err
				}
			}()
			tlsConfig := getTlsConfig(t)
			tlsConfig.ServerName = "wrong.example"
			err := publishThroughDocsTestBroker(t.Context(), "amqps://guest:guest@"+ln.Addr().String()+"/",
				docsTimeoutTestOrg, tlsConfig)
			require.Equal(t, rabbitmq.ErrDriveEventTransport, err)
			for range 3 {
				require.ErrorContains(t, docsTestReceive(t, peer), "bad certificate")
			}
		})
	})
}

func docsTestListener(t *testing.T) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

// Only the selected broker reply is withheld; the broker and amqp091-go
// perform the real protocol on both sides of this proxy. In drop mode the
// proxy closes the client immediately instead of waiting for it to leave.
func proxyDocsBroker(ln net.Listener, upstream string, class, method uint16, drop bool) (<-chan error, <-chan error) {
	withheld := make(chan error, 1)
	closed := make(chan error, 1)
	go func() {
		client, err := ln.Accept()
		if err != nil {
			withheld <- err
			return
		}
		defer client.Close()
		_ = client.SetDeadline(time.Now().Add(8 * time.Second))
		broker, err := net.DialTimeout("tcp", upstream, time.Second)
		if err != nil {
			withheld <- err
			return
		}
		defer broker.Close()
		_ = broker.SetDeadline(time.Now().Add(8 * time.Second))
		clientDone := make(chan error, 1)
		go func() {
			_, err := io.Copy(broker, client)
			clientDone <- err
		}()
		if class == 0 {
			// With no reply to intercept, only the client's closure matters.
			serverDone := make(chan struct{})
			go func() {
				_, _ = io.Copy(client, broker)
				close(serverDone)
			}()
			err := <-clientDone
			_ = broker.Close()
			_ = client.Close()
			<-serverDone
			closed <- err
			return
		}
		if err := relayDocsBrokerFrames(client, broker, class, method); err != nil {
			withheld <- err
			closed <- err
			return
		}
		if drop {
			_ = client.Close()
		}
		withheld <- nil
		closed <- <-clientDone
	}()
	return withheld, closed
}

func relayDocsBrokerFrames(client io.Writer, broker io.Reader, class, method uint16) error {
	for {
		var header [7]byte // frame type, channel, big-endian size
		if _, err := io.ReadFull(broker, header[:]); err != nil {
			return err
		}
		size := binary.BigEndian.Uint32(header[3:])
		if size > 1<<20 {
			return fmt.Errorf("unexpected test AMQP frame size %d", size)
		}
		body := make([]byte, size+1) // payload plus frame-end octet
		if _, err := io.ReadFull(broker, body); err != nil {
			return err
		}
		if header[0] == 1 && size >= 4 && binary.BigEndian.Uint16(body) == class && binary.BigEndian.Uint16(body[2:]) == method {
			return nil
		}
		if _, err := client.Write(append(header[:], body...)); err != nil {
			return err
		}
	}
}
