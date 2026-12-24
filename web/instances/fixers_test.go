package instances

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

// A preview or an apply is said explicitly: a missing or mistyped dry_run is
// refused before the instance is even read.
func TestLegacyPointersFixerRequiresAnExplicitDryRun(t *testing.T) {
	for _, value := range []string{"", "tru", "1", "yes"} {
		t.Run(value, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/?mime=application/vnd.twake.docs&app=docs-side-service&bind=docs&dry_run="+value, nil)
			c := echo.New().NewContext(req, httptest.NewRecorder())
			var httpErr *echo.HTTPError
			require.ErrorAs(t, legacyPointersFixer(c), &httpErr)
			require.Equal(t, http.StatusBadRequest, httpErr.Code)
		})
	}
}

// An apply names the files approved from a dry run.
func TestLegacyPointersFixerRequiresTheApprovedFiles(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/?mime=application/vnd.twake.docs&app=docs-side-service&bind=docs&dry_run=false", nil)
	c := echo.New().NewContext(req, httptest.NewRecorder())
	var httpErr *echo.HTTPError
	require.ErrorAs(t, legacyPointersFixer(c), &httpErr)
	require.Equal(t, http.StatusBadRequest, httpErr.Code)
}

func TestOrgContactsFixerRequiresSnapshot(t *testing.T) {
	for _, tc := range []struct{ name, count, body string }{
		{name: "missing"},
		{name: "negative", count: "-1"},
		{name: "not a number", count: "invalid"},
		{name: "missing body", count: "0"},
		{name: "missing paths", count: "0", body: "{}"},
		{name: "null paths", count: "0", body: `{"paths":null}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/?since=2026-10-07T08:00:00Z&expected_contacts="+tc.count, strings.NewReader(tc.body))
			c := echo.New().NewContext(req, httptest.NewRecorder())
			var httpErr *echo.HTTPError
			require.ErrorAs(t, orgContactsFixer(c), &httpErr)
			require.Equal(t, http.StatusBadRequest, httpErr.Code)
		})
	}
}
