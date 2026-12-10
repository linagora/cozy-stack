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
	"runtime"
	"time"

	"github.com/cozy/cozy-stack/pkg/logger"
	"golang.org/x/sync/semaphore"
)

// ErrNotPDF is the error when the file to extract a page from is not a PDF.
var ErrNotPDF = errors.New("the file is not a PDF")

var pdfHeader = []byte("%PDF-")

// Service provides methods for manipulating PDF files.
type Service struct {
	ghostscriptCmd string
	// Ghostscript runs on files chosen by users: it is given a time limit
	// and its output a size limit.
	timeout   time.Duration
	maxOutput int64
	// runs limits the Ghostscript processes that run at once, for all the
	// instances of the stack.
	runs *semaphore.Weighted
}

// NewService instantiate a new [Service].
func NewService(ghostscriptCmd string) *Service {
	runs := semaphore.NewWeighted(int64(runtime.GOMAXPROCS(0)))
	return &Service{ghostscriptCmd, 30 * time.Second, 100 << 20, runs}
}

// limitedBuffer is a buffer that refuses to grow over a limit, or drops what
// goes over it. The buffer is not embedded: io.Copy would use its ReadFrom
// and skip the limit.
type limitedBuffer struct {
	buf     bytes.Buffer
	max     int64
	discard bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if int64(b.buf.Len()+len(p)) > b.max {
		if b.discard {
			return len(p), nil
		}
		return 0, errors.New("the output is too large")
	}
	return b.buf.Write(p)
}

// ExtractPage extract a page from a PDF. The context bounds the wait for a
// free run and the run itself, which are also bounded by the timeout.
func (s *Service) ExtractPage(ctx context.Context, stdin io.Reader, page int) (*bytes.Buffer, error) {
	// Ghostscript also runs PostScript programs: only a PDF is given to it.
	header := make([]byte, len(pdfHeader))
	_, err := io.ReadFull(stdin, header)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	if !bytes.Equal(header, pdfHeader) {
		return nil, ErrNotPDF
	}
	stdin = io.MultiReader(bytes.NewReader(header), stdin)

	wait, cancelWait := context.WithTimeout(ctx, s.timeout)
	err = s.runs.Acquire(wait, 1)
	cancelWait()
	if err != nil {
		return nil, err
	}
	defer s.runs.Release(1)
	// A killed Ghostscript leaves its temporary files, like a copy of its input.
	tmp, err := os.MkdirTemp("", "gs-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)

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

	run, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	stdout := limitedBuffer{max: s.maxOutput}
	stderr := limitedBuffer{max: 64 * 1024, discard: true}
	cmd := exec.CommandContext(run, s.ghostscriptCmd, args...)
	cmd.Env = append(os.Environ(), "TMPDIR="+tmp)
	cmd.Stdin = stdin
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	// Do not wait for a child that keeps the output open after the kill.
	cmd.WaitDelay = time.Second

	if err := cmd.Run(); err != nil {
		// The caller has left: Ghostscript did not fail.
		if cerr := ctx.Err(); cerr != nil {
			return nil, cerr
		}
		logger.WithNamespace("pdf").
			WithField("stderr", stderr.buf.String()).
			Errorf("ghostscript failed: %s", err)
		return nil, fmt.Errorf("failed to run the cmd %q: %w", s.ghostscriptCmd, err)
	}
	return &stdout.buf, nil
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
