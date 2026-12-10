package pdf

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/semaphore"
)

func Test_Extract_Page(t *testing.T) {
	if testing.Short() {
		t.Skipf("this test require the \"gs\" binary, skip it due to the \"--short\" flag")
	}

	service := NewService("gs")
	input, err := os.Open("../../tests/fixtures/dev-desktop.pdf")
	require.NoError(t, err)
	defer input.Close()

	extracted, err := service.ExtractPage(context.Background(), input, 1)
	require.NoError(t, err)

	// We cannot compare the output to an expected PDF file, as there many
	// things that change from one run to another: CreationDate, uuid, etc.
	// So, we are checking that it's a PDF, and it has the expected signature
	// from ImageMagick.
	content := extracted.Bytes()
	start := []byte("%PDF-1.7")
	require.Equal(t, start, content[:len(start)])

	expected := "5b49b84d59866b2f6d825957c55c2c2681656e5de52e30c1439fbaf197fe1d14"
	cmd := exec.Command("identify", "-quiet", "-format", "%#", "-")
	cmd.Stdin = extracted
	signature, err := cmd.Output()
	require.NoError(t, err)
	require.Equal(t, []byte(expected), signature)
}

func Test_Extract_Text(t *testing.T) {
	if testing.Short() {
		t.Skipf("this test require the \"gs\" binary, skip it due to the \"--short\" flag")
	}
	service := NewService("gs")
	open := func(t *testing.T) *os.File {
		input, err := os.Open("../../tests/fixtures/text.pdf")
		require.NoError(t, err)
		t.Cleanup(func() { input.Close() })
		return input
	}

	t.Run("a PDF with text", func(t *testing.T) {
		text, err := service.ExtractText(context.Background(), open(t), 1<<20)
		require.NoError(t, err)
		assert.Equal(t, []string{"Quarterly", "report", "Café", "invoices", "2026"}, strings.Fields(string(text)))
	})

	t.Run("the text is cut at the limit", func(t *testing.T) {
		text, err := service.ExtractText(context.Background(), open(t), 12)
		require.NoError(t, err)
		assert.Len(t, text, 12)
	})

	t.Run("not a PDF", func(t *testing.T) {
		_, err := service.ExtractText(context.Background(), strings.NewReader("not a pdf"), 1<<20)
		var exit *exec.ExitError
		require.ErrorAs(t, err, &exit)
	})

	t.Run("a canceled context", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := service.ExtractText(ctx, open(t), 1<<20)
		require.ErrorIs(t, err, context.Canceled)
	})
}

// Ghostscript copies its input to a temporary file, and leaves it when it is
// killed: a fake one shows that its directory is removed.
func Test_Extract_Text_Cleans_Temporary_Files(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "gs")
	body := "#!/bin/sh\ntouch \"$TMPDIR/spool\"\necho \"$TMPDIR\" > \"$GS_TMP_RECORD\"\nprintf 'more text than the limit'\nexec sleep 60\n"
	require.NoError(t, os.WriteFile(script, []byte(body), 0o700))

	for _, tt := range []struct {
		name    string
		max     int64
		timeout time.Duration
		want    string
		err     error
	}{
		{"output limit", 9, 0, "more text", nil},
		{"deadline", 100, time.Second, "", context.DeadlineExceeded},
		{"its own timeout", 100, 0, "", ErrTextTimeout},
	} {
		t.Run(tt.name, func(t *testing.T) {
			record := filepath.Join(t.TempDir(), "tmpdir")
			t.Setenv("GS_TMP_RECORD", record)
			ctx := t.Context()
			if tt.timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tt.timeout)
				defer cancel()
			}
			if tt.err == ErrTextTimeout {
				textTimeout = time.Second
				t.Cleanup(func() { textTimeout = 30 * time.Second })
			}
			text, err := NewService(script).ExtractText(ctx, strings.NewReader(""), tt.max)
			require.ErrorIs(t, err, tt.err)
			assert.Equal(t, tt.want, string(text))

			tmp, err := os.ReadFile(record)
			require.NoError(t, err)
			require.NotEmpty(t, strings.TrimSpace(string(tmp)))
			assert.NoDirExists(t, strings.TrimSpace(string(tmp)))
		})
	}
}

// fakeGhostscript makes a command that ignores its arguments.
func fakeGhostscript(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gs")
	require.NoError(t, os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o700))
	return path
}

func TestExtractPageRefusesOtherFormats(t *testing.T) {
	// Ghostscript runs PostScript too, and a program can loop forever.
	service := NewService(fakeGhostscript(t, "exit 0"))
	_, err := service.ExtractPage(context.Background(), strings.NewReader("%!PS\n{} loop\n"), 1)
	require.ErrorIs(t, err, ErrNotPDF)
}

func TestExtractPageIsBounded(t *testing.T) {
	service := NewService(fakeGhostscript(t, "sleep 5"))
	service.timeout = 100 * time.Millisecond
	start := time.Now()
	_, err := service.ExtractPage(context.Background(), strings.NewReader("%PDF-1.7\n"), 1)
	require.Error(t, err)
	require.NotErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(start), 3*time.Second)

	// A client that leaves stops the run.
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	start = time.Now()
	_, err = NewService(fakeGhostscript(t, "sleep 5")).ExtractPage(ctx, strings.NewReader("%PDF-1.7\n"), 1)
	require.ErrorIs(t, err, context.Canceled)
	require.Less(t, time.Since(start), 3*time.Second)

	service = NewService(fakeGhostscript(t, "head -c 4096 /dev/zero"))
	service.maxOutput = 1024
	_, err = service.ExtractPage(context.Background(), strings.NewReader("%PDF-1.7\n"), 1)
	require.ErrorContains(t, err, "too large")
}

func TestExtractPageReturnsTheOutput(t *testing.T) {
	// A long stderr is cut for the log, it does not fail the run.
	service := NewService(fakeGhostscript(t, "head -c 100000 /dev/zero >&2; cat"))
	out, err := service.ExtractPage(context.Background(), strings.NewReader("%PDF-1.7\nbody"), 1)
	require.NoError(t, err)
	require.Equal(t, "%PDF-1.7\nbody", out.String())
}

func TestExtractPageRemovesTheTemporaryFiles(t *testing.T) {
	// Ghostscript copies its input in a temporary file, left there when it is killed.
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	service := NewService(fakeGhostscript(t, `touch "$TMPDIR/gs_input"; sleep 5`))
	service.timeout = 500 * time.Millisecond
	_, err := service.ExtractPage(context.Background(), strings.NewReader("%PDF-1.7\n"), 1)
	require.Error(t, err)
	entries, err := os.ReadDir(tmp)
	require.NoError(t, err)
	require.Empty(t, entries)
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("storage is down") }

func TestExtractPageKeepsAReadError(t *testing.T) {
	service := NewService(fakeGhostscript(t, "cat"))
	_, err := service.ExtractPage(context.Background(), failingReader{}, 1)
	require.ErrorContains(t, err, "storage is down")
	require.NotErrorIs(t, err, ErrNotPDF)
	_, err = service.ExtractPage(context.Background(), strings.NewReader("%PD"), 1)
	require.ErrorIs(t, err, ErrNotPDF)
}

func TestExtractPageWaitsForAFreeRun(t *testing.T) {
	service := NewService(fakeGhostscript(t, "cat"))
	service.runs = semaphore.NewWeighted(1)
	require.NoError(t, service.runs.Acquire(context.Background(), 1))

	// A caller that gives up, like a client that leaves, stops waiting.
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	_, err := service.ExtractPage(ctx, strings.NewReader("%PDF-1.7\n"), 1)
	require.ErrorIs(t, err, context.Canceled)

	// The others wait no longer than a run may last.
	service.timeout = 100 * time.Millisecond
	_, err = service.ExtractPage(context.Background(), strings.NewReader("%PDF-1.7\n"), 1)
	require.ErrorIs(t, err, context.DeadlineExceeded)

	service.runs.Release(1)
	_, err = service.ExtractPage(context.Background(), strings.NewReader("%PDF-1.7\n"), 1)
	require.NoError(t, err)
}
