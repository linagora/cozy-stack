package ai

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/web/errors"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A usage as the quota service writes it, with the spacing and the extra field
// of a body that nobody should rewrite.
const usageBody = `{
  "user": {"id": "uuid:f47ac10b-58cc-4372-a567-0e02b2c3d479", "email": "alice@example.org"},
  "as_of": "2026-12-10T14:00:00Z",
  "windows": [{"name": "session", "state": "open", "used_pct": 62.5, "resets_at": "2026-12-10T17:12:08Z"}],
  "a_field_of_a_later_version": [1,   2]
}
`

type usageCall struct {
	Method, Path, Authorization, OnBehalfOf string
}

// usageTest has a fake quota service, that the stack is configured to ask.
type usageTest struct {
	t      *testing.T
	mu     sync.Mutex
	calls  []usageCall
	status int
	body   string
	// block, when set, holds the answer until the test ends
	block chan struct{}
}

func newUsageTest(t *testing.T, status int, body string) *usageTest {
	t.Helper()
	config.UseTestFile(t)
	u := &usageTest{t: t, status: status, body: body, block: make(chan struct{})}
	quota := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.calls = append(u.calls, usageCall{
			Method:        r.Method,
			Path:          r.URL.Path,
			Authorization: r.Header.Get("Authorization"),
			OnBehalfOf:    r.Header.Get("X-Twake-On-Behalf-Of"),
		})
		status, body := u.status, u.body
		u.mu.Unlock()
		if status == 0 {
			select {
			case <-u.block:
			case <-r.Context().Done():
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(quota.Close)
	t.Cleanup(func() { close(u.block) })

	cfg := config.GetConfig()
	previous := cfg.AIQuota
	cfg.AIQuota = config.AIQuota{URL: quota.URL, APIKey: "quota-key", Timeout: time.Second}
	t.Cleanup(func() { cfg.AIQuota = previous })
	return u
}

func (u *usageTest) asked() []usageCall {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]usageCall{}, u.calls...)
}

func settingsApp() *permission.Permission {
	return &permission.Permission{Type: permission.TypeWebapp, SourceID: consts.Apps + "/" + consts.SettingsSlug}
}

func ownerOfTheInstance() *instance.Instance {
	return &instance.Instance{Domain: "alice.example.net", Email: "alice@example.org"}
}

// get calls GET /ai/usage as the holder of the permission.
func get(t *testing.T, inst *instance.Instance, pdoc *permission.Permission) *httptest.ResponseRecorder {
	t.Helper()
	e := echo.New()
	e.HTTPErrorHandler = errors.ErrorHandler
	group := e.Group("/ai", func(next echo.HandlerFunc) echo.HandlerFunc {
		return func(c echo.Context) error {
			middlewares.SetInstance(c, inst)
			if pdoc != nil {
				middlewares.ForcePermission(c, pdoc)
			}
			return next(c)
		}
	})
	Routes(group)
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/ai/usage", nil))
	return rec
}

func TestUsageGivesTheAnswerOfTheQuotaServiceToTheSettingsApp(t *testing.T) {
	u := newUsageTest(t, http.StatusOK, usageBody)

	rec := get(t, ownerOfTheInstance(), settingsApp())

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, usageBody, rec.Body.String(), "the body of the quota service, as it is")
	assert.Regexp(t, `^application/json`, rec.Header().Get("Content-Type"))
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"), "personal data is never cached")
	assert.Equal(t, []usageCall{{
		Method:        http.MethodGet,
		Path:          "/v1/me/usage",
		Authorization: "Bearer quota-key",
		OnBehalfOf:    "email:alice@example.org",
	}}, u.asked(), "the stack asks with its own key, about the owner of the instance")
}

// The route says what the owner of the instance has used: only the Settings app,
// with its own token, reads it.
func TestUsageIsOnlyForTheSettingsApp(t *testing.T) {
	for name, pdoc := range map[string]*permission.Permission{
		"another web app":            {Type: permission.TypeWebapp, SourceID: consts.Apps + "/drive"},
		"an OAuth client":            {Type: permission.TypeOauth, SourceID: "some-oauth-client"},
		"a token with the settings":  {Type: permission.TypeWebapp, SourceID: consts.Apps + "/drive", Permissions: permission.Set{{Type: consts.Settings, Verbs: permission.ALL}}},
		"a request without a token":  nil,
		"the Settings app of a name": {Type: permission.TypeWebapp, SourceID: consts.Apps + "/" + consts.SettingsSlug + "-copy"},
	} {
		t.Run(name, func(t *testing.T) {
			u := newUsageTest(t, http.StatusOK, usageBody)

			rec := get(t, ownerOfTheInstance(), pdoc)

			assert.GreaterOrEqual(t, rec.Code, http.StatusBadRequest)
			assert.Less(t, rec.Code, http.StatusInternalServerError)
			assert.NotContains(t, rec.Body.String(), "alice@example.org")
			assert.Empty(t, u.asked(), "the quota service is not asked")
		})
	}
}

// There is nothing to read: the Settings app says that the usage is not
// available.
func TestUsageIsNotFoundWhenThereIsNothingToRead(t *testing.T) {
	t.Run("without quota service", func(t *testing.T) {
		u := newUsageTest(t, http.StatusOK, usageBody)
		config.GetConfig().AIQuota = config.AIQuota{}

		rec := get(t, ownerOfTheInstance(), settingsApp())

		assert.Equal(t, http.StatusNotFound, rec.Code)
		assert.Empty(t, u.asked())
	})

	t.Run("for an instance with no email", func(t *testing.T) {
		u := newUsageTest(t, http.StatusOK, usageBody)
		inst := ownerOfTheInstance()
		inst.Email = ""

		rec := get(t, inst, settingsApp())

		assert.Equal(t, http.StatusNotFound, rec.Code)
		assert.Empty(t, u.asked())
	})

	t.Run("when the quota service does not know the owner", func(t *testing.T) {
		newUsageTest(t, http.StatusNotFound, `{"error":"unknown_user"}`)

		rec := get(t, ownerOfTheInstance(), settingsApp())

		assert.Equal(t, http.StatusNotFound, rec.Code)
	})
}

// The quota service is down, slow, or answers what is not the usage: the
// usage is not available, and the key and the address stay with the stack.
func TestUsageIsUnavailableWithoutAnAnswerToUse(t *testing.T) {
	for _, tt := range []struct {
		name   string
		status int
		body   string
	}{
		{"internal error", http.StatusInternalServerError, `{"error":"internal"}`},
		{"unavailable", http.StatusServiceUnavailable, `{"status":"unavailable"}`},
		{"wrong key", http.StatusUnauthorized, `{"error":"unauthorized"}`},
		{"key without the role", http.StatusForbidden, `{"error":"forbidden"}`},
		{"bad request", http.StatusBadRequest, `{"error":"invalid_request"}`},
		{"not json", http.StatusOK, `<html>proxy error</html>`},
		{"too large", http.StatusOK, `{"x": "` + strings.Repeat("a", 2<<20) + `"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			u := newUsageTest(t, tt.status, tt.body)

			rec := get(t, ownerOfTheInstance(), settingsApp())

			assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
			assert.NotContains(t, rec.Body.String(), "quota-key")
			assert.NotContains(t, rec.Body.String(), "unauthorized", "what the quota service said is not given to the client")
			assert.Len(t, u.asked(), 1)
		})
	}

	t.Run("slow", func(t *testing.T) {
		newUsageTest(t, 0, "")
		previous := usageTimeout
		usageTimeout = 100 * time.Millisecond
		t.Cleanup(func() { usageTimeout = previous })

		start := time.Now()
		rec := get(t, ownerOfTheInstance(), settingsApp())

		assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
		assert.Less(t, time.Since(start), 2*time.Second)
	})

	t.Run("down", func(t *testing.T) {
		newUsageTest(t, http.StatusOK, usageBody)
		config.GetConfig().AIQuota.URL = "http://127.0.0.1:1"

		rec := get(t, ownerOfTheInstance(), settingsApp())

		assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	})
}
