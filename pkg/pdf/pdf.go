// Package pdf is for manipulating PDF files.
package pdf

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/cozy/cozy-stack/pkg/logger"
)

// Service provides methods for manipulating PDF files.
type Service struct {
	ghostscriptCmd string
}

// NewService instantiate a new [Service].
func NewService(ghostscriptCmd string) *Service {
	return &Service{ghostscriptCmd}
}

// ExtractPage extract a page from a PDF.
func (s *Service) ExtractPage(stdin io.Reader, page int) (*bytes.Buffer, error) {
	args := []string{
		"-q",
		"-sDEVICE=pdfwrite",
		"-dNOPAUSE",
		"-dBATCH",
		"-dSAFER",
		fmt.Sprintf("-dFirstPage=%d", page),
		fmt.Sprintf("-dLastPage=%d", page),
		"-sOutputFile=-",
		"-", // Use stdin for input
	}

	var stdout, stderr bytes.Buffer
	cmd := exec.Command(s.ghostscriptCmd, args...)
	cmd.Stdin = stdin
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		logger.WithNamespace("pdf").
			WithField("stderr", stderr.String()).
			Errorf("ghostscript failed: %s", err)
		return nil, fmt.Errorf("failed to run the cmd %q: %w", s.ghostscriptCmd, err)
	}
	return &stdout, nil
}

// textTimeout is the time given to Ghostscript to extract the text of a PDF
// (a variable for the tests).
var textTimeout = 30 * time.Second

// ErrTextTimeout is returned when Ghostscript has not extracted the text of a
// PDF in textTimeout, while the context of the caller is still alive.
var ErrTextTimeout = errors.New("ghostscript has not extracted the text in time")

// ExtractText returns the text of a PDF in UTF-8, cut after max bytes. The
// error is an *exec.ExitError when Ghostscript cannot read the document, and
// ErrTextTimeout after textTimeout, or the error of the context.
func (s *Service) ExtractText(parent context.Context, stdin io.Reader, max int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(parent, textTimeout)
	defer cancel()
	args := []string{
		"-q",
		"-sDEVICE=txtwrite",
		"-dNOPAUSE",
		"-dBATCH",
		"-dSAFER",
		"-K1048576",        // At most 1 GB of memory
		"-sstdout=%stderr", // Keep the warnings out of the text
		"-sOutputFile=-",
		"-", // Use stdin for input
	}

	// Ghostscript copies its input to a temporary file, and leaves it when it
	// is killed: it gets its own directory, removed at the end.
	tmp, err := os.MkdirTemp("", "gs-text")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

	stderr := &head{max: 1024}
	cmd := exec.CommandContext(ctx, s.ghostscriptCmd, args...)
	cmd.Env = append(os.Environ(), "TMPDIR="+tmp)
	cmd.Stdin = stdin
	cmd.Stderr = stderr
	// Do not wait for a read of stdin that hangs once Ghostscript is gone
	cmd.WaitDelay = 5 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("failed to run the cmd %q: %w", s.ghostscriptCmd, err)
	}

	text, err := io.ReadAll(io.LimitReader(stdout, max))
	if err == nil && int64(len(text)) == max {
		// There is enough text: do not wait for the other pages
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return text, nil
	}
	if werr := cmd.Wait(); err == nil {
		err = werr
	}
	if ctx.Err() != nil {
		if parent.Err() == nil {
			return nil, ErrTextTimeout
		}
		return nil, ctx.Err()
	}
	if err != nil {
		// A PDF that Ghostscript cannot read is not an error of the stack
		logger.WithNamespace("pdf").
			WithField("stderr", string(stderr.buf)).
			Debugf("ghostscript failed: %s", err)
		return nil, fmt.Errorf("failed to run the cmd %q: %w", s.ghostscriptCmd, err)
	}
	return text, nil
}

// head keeps the first bytes written to it: a bounded part of stderr for the
// logs, which can quote the document.
type head struct {
	buf []byte
	max int
}

func (h *head) Write(p []byte) (int, error) {
	h.buf = append(h.buf, p[:min(len(p), h.max-len(h.buf))]...)
	return len(p), nil
}
