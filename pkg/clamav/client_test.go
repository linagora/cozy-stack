package clamav

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/stretchr/testify/require"
)

// silentClamd accepts the connections but never answers.
func silentClamd(t *testing.T) string {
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
	return ln.Addr().String()
}

func TestDeadlineIsTheEarliest(t *testing.T) {
	address := silentClamd(t)
	cases := []struct {
		name          string
		clientTimeout time.Duration
		ctxTimeout    time.Duration
	}{
		{"client timeout first", 200 * time.Millisecond, time.Minute},
		{"context deadline first", time.Minute, 200 * time.Millisecond},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := NewClient(address, tc.clientTimeout, logger.WithNamespace("test"))
			ctx, cancel := context.WithTimeout(context.Background(), tc.ctxTimeout)
			defer cancel()

			start := time.Now()
			_, err := c.Scan(ctx, strings.NewReader("content"))
			require.ErrorIs(t, err, ErrTimeout)
			require.Less(t, time.Since(start), 10*time.Second)
		})
	}
}

func TestPingUsesTheClientTimeout(t *testing.T) {
	c := NewClient(silentClamd(t), 200*time.Millisecond, logger.WithNamespace("test"))
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	start := time.Now()
	require.ErrorIs(t, c.Ping(ctx), ErrTimeout)
	require.Less(t, time.Since(start), 10*time.Second)
}
