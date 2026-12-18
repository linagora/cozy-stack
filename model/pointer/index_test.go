package pointer

import (
	"io"
	"net/http"
	"path"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/stretchr/testify/require"
)

type indexTransport func(*http.Request) (*http.Response, error)

func (f indexTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestPointerIndexVisibility(t *testing.T) {
	config.UseTestFile(t)
	client := config.CouchClient()
	original := client.Transport
	const missing = "no_usable_index"
	for _, tc := range []struct {
		name      string
		failures  []string
		wantError string
	}{
		{"visible after delay", []string{missing, missing}, ""},
		{"still unavailable", []string{missing, missing, missing}, missing},
		{"unrelated error", []string{missing, "bad_request"}, "bad_request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				defer func() { client.Transport = original }()
				var calls []string
				var finds int
				var lastFind time.Time
				client.Transport = indexTransport(func(req *http.Request) (*http.Response, error) {
					defer req.Body.Close()
					op := path.Base(req.URL.Path)
					calls = append(calls, op)
					status, body := 200, `{"result":"created"}`
					if op == "_find" {
						finds++
						switch finds {
						case 2:
							require.Zero(t, time.Since(lastFind))
						case 3:
							require.Equal(t, 100*time.Millisecond, time.Since(lastFind))
						}
						lastFind = time.Now()
						body = `{"docs":[{"_id":"candidate","type":"file"}]}`
						if finds <= len(tc.failures) {
							status, body = 400, `{"error":"`+tc.failures[finds-1]+`"}`
						}
					}
					return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
				})
				r := ScopeResolver{inst: &instance.Instance{Domain: "pointer.example.test"}}
				files, err := r.documentPage("text/plain", "doc", "", legacyDocumentLookup)
				if tc.wantError == "" {
					require.NoError(t, err)
					require.Len(t, files, 1)
					require.Equal(t, "candidate", files[0].ID())
				} else {
					var cause *couchdb.Error
					require.ErrorAs(t, err, &cause)
					require.Equal(t, tc.wantError, cause.Name)
					require.Empty(t, files)
				}
				want := []string{"_find", "_index", "_find"}
				if tc.failures[1] == missing {
					want = append(want, "_find")
				}
				require.Equal(t, want, calls)
			})
		})
	}
}
