package clamav

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/pkg/logger"
)

const (
	// DefaultChunkSize is the default size for streaming chunks to ClamAV
	DefaultChunkSize = 2048
	// StatusClean indicates the file is clean
	StatusClean = "clean"
	// StatusInfected indicates the file contains malware
	StatusInfected = "infected"
	// StatusError indicates an error occurred during scanning
	StatusError = "error"
)

var (
	// ErrConnectionFailed is returned when connection to ClamAV fails
	ErrConnectionFailed = errors.New("clamav: connection failed")
	// ErrScanFailed is returned when the scan operation fails
	ErrScanFailed = errors.New("clamav: scan failed")
	// ErrTimeout is returned when the scan times out
	ErrTimeout = errors.New("clamav: timeout")
)

// ScanResult contains the result of a ClamAV scan
type ScanResult struct {
	Status    string `json:"status"`     // clean, infected, error
	VirusName string `json:"virus_name"` // name of detected virus (if infected)
	Error     string `json:"error"`      // error message (if error)
}

// Client is a ClamAV client for scanning files
type Client struct {
	address string
	timeout time.Duration
	log     *logger.Entry
}

// NewClient creates a new ClamAV client
func NewClient(address string, timeout time.Duration, log *logger.Entry) *Client {
	return &Client{
		address: address,
		timeout: timeout,
		log:     log,
	}
}

// isTimeoutError checks if the error is a network timeout
func isTimeoutError(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// wrapError wraps an error with the appropriate sentinel error (ErrTimeout or provided fallback)
func wrapError(err error, fallback error) error {
	if isTimeoutError(err) {
		return fmt.Errorf("%w: %v", ErrTimeout, err)
	}
	return fmt.Errorf("%w: %v", fallback, err)
}

// deadline returns the earliest of the client timeout and the context
// deadline.
func (c *Client) deadline(ctx context.Context) time.Time {
	deadline := time.Now().Add(c.timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		return d
	}
	return deadline
}

// Ping checks if the ClamAV daemon is responsive
func (c *Client) Ping(ctx context.Context) error {
	c.log.Debugf("Pinging ClamAV daemon at %s", c.address)

	if err := ctx.Err(); err != nil {
		return wrapError(err, ErrConnectionFailed)
	}

	// One deadline for the connection and the exchange: a busy clamd can be
	// slow to accept the connection.
	deadline := c.deadline(ctx)
	dialer := &net.Dialer{Deadline: deadline}
	conn, err := dialer.DialContext(ctx, "tcp", c.address)
	if err != nil {
		c.log.Debugf("Failed to connect to ClamAV at %s: %v", c.address, err)
		return wrapError(err, ErrConnectionFailed)
	}
	defer conn.Close()

	if err := conn.SetDeadline(deadline); err != nil {
		return wrapError(err, ErrConnectionFailed)
	}

	_, err = conn.Write([]byte("nPING\n"))
	if err != nil {
		return wrapError(err, ErrConnectionFailed)
	}

	reader := bufio.NewReader(conn)
	response, err := reader.ReadString('\n')
	if err != nil {
		return wrapError(err, ErrConnectionFailed)
	}

	response = strings.TrimSpace(response)
	if response != "PONG" {
		c.log.Debugf("Unexpected PING response from ClamAV: %s", response)
		return fmt.Errorf("%w: unexpected PING response: %s", ErrConnectionFailed, response)
	}

	c.log.Debugf("ClamAV daemon at %s is responsive", c.address)
	return nil
}

// Scan scans content from a reader using the INSTREAM protocol
func (c *Client) Scan(ctx context.Context, r io.Reader) (*ScanResult, error) {
	c.log.Debugf("Starting scan via ClamAV at %s", c.address)
	startTime := time.Now()

	if err := ctx.Err(); err != nil {
		return errorResult("context cancelled", err), wrapError(err, ErrScanFailed)
	}

	c.log.Debugf("Connecting to ClamAV daemon at %s", c.address)
	// One deadline for the connection and the exchange: a busy clamd can be
	// slow to accept the connection.
	deadline := c.deadline(ctx)
	dialer := &net.Dialer{Deadline: deadline}
	conn, err := dialer.DialContext(ctx, "tcp", c.address)
	if err != nil {
		c.log.Debugf("Failed to connect to ClamAV at %s: %v", c.address, err)
		return errorResult("connection failed", err), wrapError(err, ErrConnectionFailed)
	}
	defer conn.Close()

	if err := conn.SetDeadline(deadline); err != nil {
		return errorResult("failed to set deadline", err), wrapError(err, ErrConnectionFailed)
	}

	// Send INSTREAM command
	c.log.Debugf("Sending INSTREAM command to ClamAV")
	if _, err = conn.Write([]byte("nINSTREAM\n")); err != nil {
		c.log.Debugf("Failed to send INSTREAM command: %v", err)
		return errorResult("failed to send INSTREAM command", err), wrapError(err, ErrScanFailed)
	}

	// Stream file content using chunked writer
	c.log.Debugf("Streaming content to ClamAV")
	if err := c.streamContent(conn, r); err != nil {
		c.log.Debugf("Failed to stream content: %v", err)
		return errorResult("failed to stream content", err), wrapError(err, ErrScanFailed)
	}

	// Send terminator (4 zero bytes)
	c.log.Debugf("Sending stream terminator")
	if _, err := conn.Write([]byte{0, 0, 0, 0}); err != nil {
		return errorResult("failed to send terminator", err), wrapError(err, ErrScanFailed)
	}

	// Read response
	c.log.Debugf("Reading scan response from ClamAV")
	reader := bufio.NewReader(conn)
	response, err := reader.ReadString('\n')
	// Without a reply, clamd has closed the connection (a restart for
	// example): it is a failure of the scan, not a verdict.
	if err != nil && (err != io.EOF || strings.TrimSpace(response) == "") {
		c.log.Debugf("Failed to read response: %v", err)
		return errorResult("failed to read response", err), wrapError(err, ErrScanFailed)
	}

	result := parseResponse(strings.TrimSpace(response))
	c.log.Debugf("Scan completed in %v, status: %s", time.Since(startTime), result.Status)

	return result, nil
}

// streamContent streams the content to ClamAV using the INSTREAM chunked protocol
func (c *Client) streamContent(conn net.Conn, r io.Reader) error {
	// The ClamAV INSTREAM protocol format is:
	// [4-byte length][data chunk][4-byte length][data chunk]...[0x00000000]
	buf := make([]byte, DefaultChunkSize)
	lenBuf := make([]byte, 4)

	for {
		n, readErr := r.Read(buf)
		if n > 0 {
			// Send chunk length (4-byte big-endian)
			binary.BigEndian.PutUint32(lenBuf, uint32(n))
			if _, err := conn.Write(lenBuf); err != nil {
				return fmt.Errorf("failed to send chunk length: %w", err)
			}

			// Send chunk data
			if _, err := conn.Write(buf[:n]); err != nil {
				return fmt.Errorf("failed to send chunk data: %w", err)
			}
		}

		if readErr == io.EOF {
			return nil
		}
		if readErr != nil {
			return fmt.Errorf("failed to read content: %w", readErr)
		}
	}
}

// errorResult creates an error ScanResult with the given message and error
func errorResult(msg string, err error) *ScanResult {
	errMsg := msg
	if err != nil {
		errMsg = fmt.Sprintf("%s: %v", msg, err)
	}
	return &ScanResult{
		Status: StatusError,
		Error:  errMsg,
	}
}

// parseResponse parses the ClamAV response string
// Format: "stream: OK" for clean, "stream: <virus name> FOUND" for infected
func parseResponse(response string) *ScanResult {
	// Remove "stream: " prefix if present
	response = strings.TrimPrefix(response, "stream: ")

	if response == "OK" {
		return &ScanResult{
			Status: StatusClean,
		}
	}

	if strings.HasSuffix(response, " FOUND") {
		virusName := strings.TrimSuffix(response, " FOUND")
		return &ScanResult{
			Status:    StatusInfected,
			VirusName: virusName,
		}
	}

	// Check for error responses
	if strings.HasPrefix(response, "ERROR") || strings.Contains(response, "error") {
		return errorResult(response, nil)
	}

	// Unknown response
	return errorResult(fmt.Sprintf("unknown response: %s", response), nil)
}
