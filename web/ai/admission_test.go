package ai

import (
	"encoding/json"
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

// relayTest has a fake openRAG and a fake quota service, the stack being
// configured to call both.
type relayTest struct {
	t *testing.T

	mu        sync.Mutex
	forwarded []string // the bodies openRAG got
	asked     []map[string]interface{}
	answer    func(w http.ResponseWriter) // of the quota service
}

func newRelayTest(t *testing.T) *relayTest {
	t.Helper()
	config.UseTestFile(t)
	r := &relayTest{t: t}
	r.admit()

	openRAG := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.forwarded = append(r.forwarded, string(body))
		r.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(openRAG.Close)
	quota := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		assert.Equal(t, http.MethodPost, req.Method)
		assert.Equal(t, "/v1/admission", req.URL.Path)
		assert.Equal(t, "Bearer quota-key", req.Header.Get("Authorization"))
		var body map[string]interface{}
		assert.NoError(t, json.NewDecoder(req.Body).Decode(&body))
		r.mu.Lock()
		r.asked = append(r.asked, body)
		answer := r.answer
		r.mu.Unlock()
		answer(w)
	}))
	t.Cleanup(quota.Close)

	cfg := config.GetConfig()
	previousServers, previousQuota := cfg.RAGServers, cfg.AIQuota
	cfg.RAGServers = map[string]config.RAGServer{config.DefaultInstanceContext: {URL: openRAG.URL, APIKey: "test-key"}}
	cfg.AIQuota = config.AIQuota{URL: quota.URL, APIKey: "quota-key", Timeout: time.Second}
	t.Cleanup(func() { cfg.RAGServers, cfg.AIQuota = previousServers, previousQuota })
	return r
}

func (r *relayTest) setAnswer(status int, body string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answer = func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

func (r *relayTest) admit() { r.setAnswer(http.StatusOK, `{"admitted": true, "refusal": null}`) }

func (r *relayTest) refuse(window, resetsAt string, retryAfter int) {
	body, _ := json.Marshal(map[string]interface{}{
		"admitted": false,
		"refusal": map[string]interface{}{
			"window": window, "resets_at": resetsAt, "retry_after_seconds": retryAfter, "timezone": "Europe/Paris",
		},
	})
	r.setAnswer(http.StatusOK, string(body))
}

func (r *relayTest) asks() []map[string]interface{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]map[string]interface{}{}, r.asked...)
}

func (r *relayTest) reachedOpenRAG() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string{}, r.forwarded...)
}

// call runs a route of the relay as the client of an app that may read the
// files.
func (r *relayTest) call(handler echo.HandlerFunc, body string, files bool) *httptest.ResponseRecorder {
	r.t.Helper()
	e := echo.New()
	e.HTTPErrorHandler = errors.ErrorHandler
	rec := httptest.NewRecorder()
	c := e.NewContext(httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)), rec)
	middlewares.SetInstance(c, &instance.Instance{Domain: "alice.example"})
	perms := permission.Set{{Type: consts.ChatConversations}}
	if files {
		perms = append(perms, permission.Rule{Type: consts.Files})
	}
	middlewares.ForcePermission(c, &permission.Permission{Permissions: perms})
	if err := handler(c); err != nil {
		e.HTTPErrorHandler(err, c)
	}
	return rec
}

func TestRelayAsksAdmissionOfTheInstance(t *testing.T) {
	r := newRelayTest(t)

	rec := r.call(OpenAICompletion, `{"messages":[],"stream":false}`, false)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, []map[string]interface{}{{
		"user":           "instance:alice.example",
		"service":        "cozy-stack",
		"service_detail": "cozy-stack.scribe-relay",
		"initiator":      "user",
	}}, r.asks())
	assert.Len(t, r.reachedOpenRAG(), 1)
}

// The refusals of examples/refusal in the contracts, for a chat completion
// whether it is streamed or not: the status, Retry-After and the body of the
// gateway, so that the apps that read them for the gateway read them here.
func TestRelayRefusedByTheQuotaAnswersLikeTheGateway(t *testing.T) {
	for _, tt := range []struct {
		name, request, window, resetsAt string
		retryAfter                      int
		files                           bool
	}{
		{"not streamed", `{"messages":[],"stream":false}`, "week", "2026-12-13T23:00:00Z", 291600, false},
		{"streamed", `{"messages":[],"stream":true}`, "week", "2026-12-13T23:00:00Z", 291600, false},
		{"from the documents", `{"model":"openrag-alice.example","messages":[]}`, "year", "2027-03-01T23:00:00Z", 6184800, true},
		{"the key of the client", `{"messages":[],"metadata":{"llm_override":{"api_key":"key-of-the-client"}}}`, "year", "2027-03-01T23:00:00Z", 6184800, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRelayTest(t)
			r.refuse(tt.window, tt.resetsAt, tt.retryAfter)

			rec := r.call(OpenAICompletion, tt.request, tt.files)

			require.Equal(t, http.StatusTooManyRequests, rec.Code)
			assert.Equal(t, time.Duration(tt.retryAfter)*time.Second, retryAfter(t, rec))
			assert.Regexp(t, `^application/json`, rec.Header().Get("Content-Type"))
			assert.JSONEq(t, `{
				"error": {
					"message": "AI usage limit reached: `+tt.window+` window. It resets at `+tt.resetsAt+`.",
					"type": "ai_quota_exceeded",
					"param": null,
					"code": "429",
					"provider_specific_fields": {"window": "`+tt.window+`", "resets_at": "`+tt.resetsAt+`"}
				}
			}`, rec.Body.String())
			assert.Empty(t, r.reachedOpenRAG(), "a refused request does not reach openRAG")
		})
	}
}

func retryAfter(t *testing.T, rec *httptest.ResponseRecorder) time.Duration {
	t.Helper()
	d, err := time.ParseDuration(rec.Header().Get("Retry-After") + "s")
	require.NoError(t, err, "Retry-After is in whole seconds")
	return d
}

// A request the stack refuses anyway is not worth a question to the quota
// service.
func TestRelayAsksAdmissionOnlyForTheRequestsItWouldForward(t *testing.T) {
	r := newRelayTest(t)
	r.refuse("week", "2026-12-13T23:00:00Z", 291600)

	for name, tt := range map[string]struct {
		request string
		files   bool
		status  int
	}{
		"invalid JSON":              {`{`, false, http.StatusBadRequest},
		"model of another instance": {`{"model":"openrag-bob.example"}`, true, http.StatusForbidden},
		"documents without files":   {`{"model":"openrag-alice.example"}`, false, http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			rec := r.call(OpenAICompletion, tt.request, tt.files)
			assert.Equal(t, tt.status, rec.Code)
		})
	}
	assert.Empty(t, r.asks())
}

// The tools are not a chat completion: they are not asked about.
func TestRelayDoesNotAskAboutTheTools(t *testing.T) {
	r := newRelayTest(t)
	r.refuse("week", "2026-12-13T23:00:00Z", 291600)

	rec := r.call(ExecuteTool, `{}`, false)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, r.asks())
	assert.Len(t, r.reachedOpenRAG(), 1)
}

func TestRelayGoesOnWithoutAnAnswerOfTheQuotaService(t *testing.T) {
	for name, status := range map[string]int{"error": http.StatusInternalServerError, "unauthorized": http.StatusUnauthorized} {
		t.Run(name, func(t *testing.T) {
			r := newRelayTest(t)
			r.setAnswer(status, `{"error":"internal"}`)

			rec := r.call(OpenAICompletion, `{"messages":[]}`, false)

			assert.Equal(t, http.StatusOK, rec.Code)
			assert.Len(t, r.reachedOpenRAG(), 1)
		})
	}
}

func TestRelayWithoutQuotaServiceAsksNothing(t *testing.T) {
	r := newRelayTest(t)
	r.refuse("week", "2026-12-13T23:00:00Z", 291600)
	config.GetConfig().AIQuota = config.AIQuota{}

	rec := r.call(OpenAICompletion, `{"messages":[]}`, false)

	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, r.asks())
}
