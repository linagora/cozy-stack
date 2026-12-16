package request

import (
	"bytes"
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

func TestSuccessBodyIsBounded(t *testing.T) {
	body := bytes.Repeat([]byte("a"), MaxJSONBody+1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	t.Cleanup(ts.Close)
	read := func(noLimit bool) (int64, error) {
		res, err := Req(&Options{Method: http.MethodGet, Domain: ts.Listener.Addr().String(), Scheme: "http", Path: "/", NoBodyLimit: noLimit})
		require.NoError(t, err)
		defer res.Body.Close()
		return io.Copy(io.Discard, res.Body)
	}

	_, err := read(false)
	var tooBig *http.MaxBytesError
	require.ErrorAs(t, err, &tooBig)

	n, err := read(true)
	require.NoError(t, err)
	require.EqualValues(t, MaxJSONBody+1, n)
}
