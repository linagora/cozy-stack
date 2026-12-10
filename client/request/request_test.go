package request

import (
	"bytes"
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
