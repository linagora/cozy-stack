package rag

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/pkg/config/config"
)

// QuotaKey is the key the stack presents to the fake quota service.
const QuotaKey = "quota-key"

// QuotaRequest is an admission request the fake quota service got.
type QuotaRequest struct {
	Method        string
	Path          string
	Authorization string
	ContentType   string
	// OnBehalfOf is the person a service key acts for, in the header of the
	// routes that read a user's data.
	OnBehalfOf string
	Body       map[string]interface{}
}

// FakeQuotaService is a quota service that answers the admission requests, and
// records them. It admits everything until the test says otherwise.
type FakeQuotaService struct {
	URL string

	mu       sync.Mutex
	handler  http.HandlerFunc
	requests []QuotaRequest
}

func NewFakeQuotaService(t *testing.T) *FakeQuotaService {
	t.Helper()
	f := &FakeQuotaService{}
	f.Admit()
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	f.URL = srv.URL
	return f
}

func (f *FakeQuotaService) serve(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	req := QuotaRequest{
		Method:        r.Method,
		Path:          r.URL.Path,
		Authorization: r.Header.Get("Authorization"),
		ContentType:   r.Header.Get("Content-Type"),
		OnBehalfOf:    r.Header.Get("X-Twake-On-Behalf-Of"),
	}
	_ = json.Unmarshal(raw, &req.Body)
	f.mu.Lock()
	f.requests = append(f.requests, req)
	handler := f.handler
	f.mu.Unlock()
	handler(w, r)
}

// Use makes the stack ask this quota service, with the key QuotaKey and the
// given timeout, until the test ends.
func (f *FakeQuotaService) Use(t *testing.T, timeout time.Duration) {
	t.Helper()
	cfg := config.GetConfig()
	previous := cfg.AIQuota
	cfg.AIQuota = config.AIQuota{URL: f.URL, APIKey: QuotaKey, Timeout: timeout}
	t.Cleanup(func() { cfg.AIQuota = previous })
}

// Handle replaces the way the quota service answers.
func (f *FakeQuotaService) Handle(handler http.HandlerFunc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handler = handler
}

// Admit makes the quota service admit every request.
func (f *FakeQuotaService) Admit() {
	f.Answer(http.StatusOK, `{"admitted": true, "refusal": null}`)
}

// Refuse makes the quota service refuse every request with the window, as the
// contracts write the answer: resetsAt is an instant in UTC, whole seconds.
func (f *FakeQuotaService) Refuse(window, resetsAt string, retryAfterSeconds int) {
	f.Answer(http.StatusOK, refusalBody(window, resetsAt, retryAfterSeconds))
}

// RefuseAfter makes the quota service admit the first n requests, and refuse the
// following ones.
func (f *FakeQuotaService) RefuseAfter(n int, window, resetsAt string, retryAfterSeconds int) {
	refusal := refusalBody(window, resetsAt, retryAfterSeconds)
	var asked atomic.Int32
	f.Handle(func(w http.ResponseWriter, _ *http.Request) {
		body := refusal
		if int(asked.Add(1)) <= n {
			body = `{"admitted": true, "refusal": null}`
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	})
}

func refusalBody(window, resetsAt string, retryAfterSeconds int) string {
	body, _ := json.Marshal(map[string]interface{}{
		"admitted": false,
		"refusal": map[string]interface{}{
			"window":              window,
			"resets_at":           resetsAt,
			"retry_after_seconds": retryAfterSeconds,
			"timezone":            "Europe/Paris",
		},
	})
	return string(body)
}

// Answer makes the quota service answer every request with the status and the
// body.
func (f *FakeQuotaService) Answer(status int, body string) {
	f.Handle(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
}

// Requests returns the admission requests the quota service got.
func (f *FakeQuotaService) Requests() []QuotaRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]QuotaRequest{}, f.requests...)
}

// Asked counts the requests about a service detail.
func (f *FakeQuotaService) Asked(detail string) int {
	n := 0
	for _, req := range f.Requests() {
		if req.Body["service_detail"] == detail {
			n++
		}
	}
	return n
}
