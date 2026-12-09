package request

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestErrorBodyIsBounded(t *testing.T) {
	// The other side can be any server, like the Cozy a recipient gives.
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write(bytes.Repeat([]byte("a"), 4*maxErrorBody))
	}))
	t.Cleanup(ts.Close)

	_, err := Req(&Options{Method: http.MethodGet, Domain: ts.Listener.Addr().String(), Scheme: "http", Path: "/"})
	var reqErr *Error
	require.ErrorAs(t, err, &reqErr)
	require.Equal(t, maxErrorBody, len(reqErr.Detail))
}
