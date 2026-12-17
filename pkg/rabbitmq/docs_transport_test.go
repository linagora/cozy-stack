package rabbitmq_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

const docsTimeoutTestQueue = "twake-docs-side-service.drive-events.timeout-test"

func publishThroughDocsTestBroker(ctx context.Context, endpoint string, tlsConfig *tls.Config) error {
	connection := rabbitmq.NewRabbitMQConnection(endpoint)
	connection.TLSConfig = tlsConfig
	manager := rabbitmq.NewRabbitMQManager(connection, nil)
	svc := &rabbitmq.RabbitMQService{Managers: map[string]*rabbitmq.RabbitMQManager{"default": manager}}
	return svc.PublishDriveEventToDocs(ctx, &instance.Instance{OrgID: "timeout-test"}, "timeout-test",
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
				result <- publishThroughDocsTestBroker(ctx, scheme+"://"+ln.Addr().String()+"/", nil)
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

	for _, tc := range []struct {
		name          string
		class, method uint16
		want          error
		delivered     bool
		callerTimeout bool
	}{
		{"connection-open", 10, 41, context.DeadlineExceeded, false, true},
		{"channel-open", 20, 11, context.DeadlineExceeded, false, true},
		{"confirm-select", 85, 11, context.DeadlineExceeded, false, false},
		{"publish-ack", 60, 80, context.DeadlineExceeded, true, true},
		{"channel-close-after-ack", 20, 41, nil, true, true},
		{"connection-close-after-ack", 10, 51, nil, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ln := docsTestListener(t)
			started, closed := proxyDocsBroker(ln, node.MappedAMQP, tc.class, tc.method, false)
			ctx := t.Context()
			start := time.Now()
			if tc.callerTimeout {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, time.Second)
				defer cancel()
			}
			result := make(chan error, 1)
			go func() {
				result <- publishThroughDocsTestBroker(ctx, "amqp://guest:guest@"+ln.Addr().String()+"/", nil)
			}()
			require.NoError(t, docsTestReceive(t, started), "must stall at the intended AMQP reply")
			got := docsTestReceive(t, result)
			if tc.want == nil {
				require.NoError(t, got, "cleanup failure must not discard the received ACK")
			} else {
				require.ErrorIs(t, got, tc.want)
			}
			require.NoError(t, docsTestReceive(t, closed), "the stalled peer must see EOF")
			if tc.callerTimeout {
				require.Less(t, time.Since(start), 3*time.Second, "must complete and close near the caller deadline, not at the fallback deadline")
			}
			msg, received, err := ch.Get(docsTimeoutTestQueue, true)
			require.NoError(t, err)
			require.Equal(t, tc.delivered, received)
			if received {
				require.Equal(t, "transport-1", msg.MessageId)
				_, received, err = ch.Get(docsTimeoutTestQueue, true)
				require.NoError(t, err)
				require.False(t, received, "must not retry a publish with an unknown outcome")
			}
		})
	}

	t.Run("lost ACK with time left", func(t *testing.T) {
		ln := docsTestListener(t)
		acked, _ := proxyDocsBroker(ln, node.MappedAMQP, 60, 80, true)
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		result := make(chan error, 1)
		go func() {
			result <- publishThroughDocsTestBroker(ctx, "amqp://guest:guest@"+ln.Addr().String()+"/", nil)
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
		ca, err := os.ReadFile("testdata/ca.pem")
		require.NoError(t, err)
		roots := x509.NewCertPool()
		require.True(t, roots.AppendCertsFromPEM(ca))
		serverTLS := &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
		t.Run("trusted", func(t *testing.T) {
			ln := tls.NewListener(docsTestListener(t), serverTLS)
			// No such method in AMQP: let every frame from the real broker through.
			_, closed := proxyDocsBroker(ln, node.MappedAMQP, 0, 0, false)
			require.NoError(t, publishThroughDocsTestBroker(t.Context(), "amqps://guest:guest@"+ln.Addr().String()+"/",
				&tls.Config{RootCAs: roots, ServerName: "localhost", MinVersion: tls.VersionTLS12}))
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
			err := publishThroughDocsTestBroker(t.Context(), "amqps://guest:guest@"+ln.Addr().String()+"/",
				&tls.Config{RootCAs: roots, ServerName: "wrong.example", MinVersion: tls.VersionTLS12})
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
	started := make(chan error, 1)
	closed := make(chan error, 1)
	go func() {
		client, err := ln.Accept()
		if err != nil {
			started <- err
			return
		}
		defer client.Close()
		_ = client.SetDeadline(time.Now().Add(8 * time.Second))
		broker, err := net.DialTimeout("tcp", upstream, time.Second)
		if err != nil {
			started <- err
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
			started <- err
			closed <- err
			return
		}
		if drop {
			_ = client.Close()
		}
		started <- nil
		closed <- <-clientDone
	}()
	return started, closed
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
