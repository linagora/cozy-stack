package clamav

import (
	"context"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/stretchr/testify/require"
)

// TestScanWithoutReplyFails tests that clamd closing the connection without a
// reply (a restart for example) is a failure, not a verdict.
func TestScanWithoutReplyFails(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		// nINSTREAM\n, one chunk of "content" and the terminator.
		_, _ = io.ReadFull(conn, make([]byte, 10+4+7+4))
	}()

	client := NewClient(ln.Addr().String(), 10*time.Second, logger.WithNamespace("test"))
	_, err = client.Scan(context.Background(), strings.NewReader("content"))
	require.ErrorIs(t, err, ErrScanFailed)
}
