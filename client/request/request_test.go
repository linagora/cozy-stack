package request

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestErrorBodyIsBounded(t *testing.T) {
	// The other side can be any server, like the Cozy a recipient gives: its
	// body never ends, so the client must stop reading on its own.
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		chunk := bytes.Repeat([]byte("a"), 4096)
		for r.Context().Err() == nil {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	t.Cleanup(ts.Close)

	_, err := Req(&Options{Method: http.MethodGet, Domain: ts.Listener.Addr().String(), Scheme: "http", Path: "/"})
	var reqErr *Error
	require.ErrorAs(t, err, &reqErr)
	require.Equal(t, maxErrorBody, len(reqErr.Detail))
}

// endlessJSON is a JSON string that never ends, and counts what was read.
type endlessJSON struct{ read int }

var errReadTooFar = errors.New("read past twice the limit")

func (e *endlessJSON) Read(p []byte) (int, error) {
	if e.read > 2*MaxJSONBody {
		return 0, errReadTooFar
	}
	for i := range p {
		p[i] = 'a'
	}
	if e.read == 0 {
		p[0] = '"'
	}
	e.read += len(p)
	return len(p), nil
}

func TestReadJSONIsBounded(t *testing.T) {
	body := &endlessJSON{}
	var s string
	err := ReadJSON(io.NopCloser(body), &s)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.LessOrEqual(t, body.read, MaxJSONBody)
}
