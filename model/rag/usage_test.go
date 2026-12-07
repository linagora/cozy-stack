package rag_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/rag"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A usage as the quota service writes it, with the spacing and the extra field
// of a body that nobody should rewrite.
const usageBody = `{
  "user": {"id": "uuid:f47ac10b-58cc-4372-a567-0e02b2c3d479", "email": "alice@example.org"},
  "as_of": "2026-12-10T14:00:00Z",
  "mode": "caps",
  "windows": [{"name": "session", "state": "open", "used_pct": 62.5, "resets_at": "2026-12-10T17:12:08Z"}],
  "a_field_of_a_later_version": [1,   2]
}
`

func ownerInstance() *instance.Instance {
	return &instance.Instance{Domain: "alice.example.net", Email: "alice@example.org"}
}

func serveUsage(quota *rag.FakeQuotaService, status int, body string) {
	quota.Handle(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
}

func TestUsageReadsWhatTheOwnerHasUsed(t *testing.T) {
	config.UseTestFile(t)
	quota := rag.NewFakeQuotaService(t)
	quota.Use(t, time.Second)
	serveUsage(quota, http.StatusOK, usageBody)

	body, err := rag.Usage(context.Background(), ownerInstance(), time.Second)

	require.NoError(t, err)
	assert.Equal(t, usageBody, string(body), "the body of the quota service, as it is")
	require.Len(t, quota.Requests(), 1)
	got := quota.Requests()[0]
	assert.Equal(t, http.MethodGet, got.Method)
	assert.Equal(t, "/v1/me/usage", got.Path)
	assert.Equal(t, "Bearer "+rag.QuotaKey, got.Authorization)
	assert.Equal(t, "email:alice@example.org", got.OnBehalfOf, "the person is the owner of the instance, a typed identifier")
}

func TestUsageKeepsThePathOfTheQuotaService(t *testing.T) {
	config.UseTestFile(t)
	quota := rag.NewFakeQuotaService(t)
	quota.Use(t, time.Second)
	config.GetConfig().AIQuota.URL += "/quota/"
	serveUsage(quota, http.StatusOK, usageBody)

	_, err := rag.Usage(context.Background(), ownerInstance(), time.Second)

	require.NoError(t, err)
	assert.Equal(t, "/quota/v1/me/usage", quota.Requests()[0].Path)
}

func TestUsageAsksNothingWithoutQuotaService(t *testing.T) {
	config.UseTestFile(t)
	quota := rag.NewFakeQuotaService(t)
	cfg := config.GetConfig()
	previous := cfg.AIQuota
	cfg.AIQuota = config.AIQuota{}
	t.Cleanup(func() { cfg.AIQuota = previous })

	_, err := rag.Usage(context.Background(), ownerInstance(), time.Second)

	require.ErrorIs(t, err, rag.ErrNoQuotaService)
	assert.Empty(t, quota.Requests())
}

// The quota service is asked about a person: an instance that does not say who
// its owner is, or in a way that cannot be a typed identifier, is not asked about.
func TestUsageNeedsTheEmailOfTheOwner(t *testing.T) {
	for _, email := range []string{"", "no-at-sign", "two@@signs.example", "with a space@example.org", "line\nfeed@example.org", "@example.org", "alice@"} {
		t.Run("email "+email, func(t *testing.T) {
			config.UseTestFile(t)
			quota := rag.NewFakeQuotaService(t)
			quota.Use(t, time.Second)
			inst := ownerInstance()
			inst.Email = email

			_, err := rag.Usage(context.Background(), inst, time.Second)

			require.ErrorIs(t, err, rag.ErrNoOwner)
			assert.Empty(t, quota.Requests())
		})
	}
}

func TestUsageOfAnOwnerTheQuotaServiceDoesNotKnow(t *testing.T) {
	config.UseTestFile(t)
	quota := rag.NewFakeQuotaService(t)
	quota.Use(t, time.Second)
	serveUsage(quota, http.StatusNotFound, `{"error":"unknown_user"}`)

	_, err := rag.Usage(context.Background(), ownerInstance(), time.Second)

	require.ErrorIs(t, err, rag.ErrUnknownOwner)
}

// What is not the usage of the owner is an error, whatever the way the quota
// service fails: the caller says that the usage is not available.
func TestUsageFailsWithoutAnAnswerToUse(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		body   string
	}{
		{"bad request", http.StatusBadRequest, `{"error":"invalid_request"}`},
		{"wrong key", http.StatusUnauthorized, `{"error":"unauthorized"}`},
		{"key without the role", http.StatusForbidden, `{"error":"forbidden"}`},
		{"internal error", http.StatusInternalServerError, `{"error":"internal"}`},
		{"unavailable", http.StatusServiceUnavailable, `{"status":"unavailable"}`},
		{"not json", http.StatusOK, `<html>proxy error</html>`},
		{"empty", http.StatusOK, ``},
		{"too large", http.StatusOK, `{"x": "` + strings.Repeat("a", 2<<20) + `"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			config.UseTestFile(t)
			quota := rag.NewFakeQuotaService(t)
			quota.Use(t, time.Second)
			serveUsage(quota, tt.status, tt.body)

			body, err := rag.Usage(context.Background(), ownerInstance(), time.Second)

			require.Error(t, err)
			assert.Nil(t, body)
			assert.NotErrorIs(t, err, rag.ErrNoQuotaService)
			assert.NotErrorIs(t, err, rag.ErrNoOwner)
			assert.NotErrorIs(t, err, rag.ErrUnknownOwner)
			assert.Len(t, quota.Requests(), 1, "one try")
		})
	}
}

func TestUsageGivesUpWhenTheQuotaServiceIsSlowOrDown(t *testing.T) {
	config.UseTestFile(t)
	quota := rag.NewFakeQuotaService(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	quota.Handle(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	quota.Use(t, time.Second)

	start := time.Now()
	_, err := rag.Usage(context.Background(), ownerInstance(), 100*time.Millisecond)

	require.Error(t, err)
	assert.Less(t, time.Since(start), 2*time.Second, "the timeout of the call is the one asked, not the one of the configuration")

	// Nothing listens on that address
	config.GetConfig().AIQuota.URL = "http://127.0.0.1:1"
	_, err = rag.Usage(context.Background(), ownerInstance(), time.Second)
	require.Error(t, err)
}
