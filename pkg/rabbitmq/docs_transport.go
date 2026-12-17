package rabbitmq

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"
)

const docsPublishTimeout = 5 * time.Second

func (m *RabbitMQManager) publishDocsBody(ctx context.Context, req PublishRequest, body []byte) error {
	ctx, cancel := context.WithTimeout(ctx, docsPublishTimeout)
	defer cancel()

	url := m.connection.url
	uri, err := amqp.ParseURI(url)
	if err != nil {
		return err
	}
	dialTimeout := time.Duration(uri.ConnectionTimeout) * time.Millisecond
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			if err := sleepContext(ctx, nextBackoff(attempt-1)); err != nil {
				return err
			}
		}

		conn, closeSocket, dialErr := dialDocsBroker(ctx, url, dialTimeout, m.docsTLS)
		if dialErr != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			err = dialErr
			continue
		}

		// Keep cancellation armed through channel and connection cleanup.
		defer closeSocket()
		defer conn.Close()
		err = publishOnConnection(ctx, conn, req, body)
		if err != nil && !errors.Is(err, ErrPublishReturned) && !errors.Is(err, ErrPublishNacked) && ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	return err
}

func dialDocsBroker(ctx context.Context, url string, timeout time.Duration, template *tls.Config) (*amqp.Connection, func(), error) {
	tlsConfig := template.Clone()
	if tlsConfig == nil {
		tlsConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	dialer := net.Dialer{Timeout: timeout}
	closeSocket := func() {}
	conn, err := amqp.DialConfig(url, amqp.Config{
		TLSClientConfig: tlsConfig,
		Dial: func(network, addr string) (net.Conn, error) {
			socket, err := dialer.DialContext(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			// AMQP clears its handshake deadline on open-ok. Close the private
			// socket on cancellation even during channel/confirm RPCs.
			stop := context.AfterFunc(ctx, func() { _ = socket.Close() })
			closeSocket = func() {
				stop()
				_ = socket.Close()
			}
			if timeout != 0 {
				if err := socket.SetDeadline(time.Now().Add(timeout)); err != nil {
					return nil, err
				}
			}
			return socket, nil
		},
	})
	if err != nil {
		closeSocket()
		return nil, nil, err
	}
	return conn, closeSocket, nil
}
