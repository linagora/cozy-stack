package clamav

import (
	"bytes"
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/stretchr/testify/require"
)

func TestTimeoutShorterThanContextDeadline(t *testing.T) {
	// A clamd that accepts the connection but never answers.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			t.Cleanup(func() { _ = conn.Close() })
		}
	}()

	c := NewClient(ln.Addr().String(), 200*time.Millisecond, logger.WithNamespace("test"))
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	start := time.Now()
	_, err = c.Scan(ctx, bytes.NewReader([]byte("content")))
	require.True(t, errors.Is(err, ErrTimeout), "got %v", err)
	require.Less(t, time.Since(start), 10*time.Second)

	start = time.Now()
	err = c.Ping(ctx)
	require.True(t, errors.Is(err, ErrTimeout), "got %v", err)
	require.Less(t, time.Since(start), 10*time.Second)
}
