package rag_test

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/rag"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/metrics"
	promtestutil "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func aliceInstance() *instance.Instance {
	return &instance.Instance{Domain: "alice.example.net"}
}

// admit asks the quota service about the instance of Alice.
func admit(detail rag.AdmissionDetail) *rag.RefusalError {
	return rag.Admit(context.Background(), aliceInstance(), rag.TestingLogger(), detail)
}

// admissions reads how many times the stack asked about a service detail, with
// the outcome.
func admissions(detail rag.AdmissionDetail, outcome string) float64 {
	return promtestutil.ToFloat64(metrics.AIQuotaAdmissions.WithLabelValues(string(detail), outcome))
}

func TestAdmitAsksAboutTheInstance(t *testing.T) {
	config.UseTestFile(t)
	quota := rag.NewFakeQuotaService(t)
	quota.Use(t, time.Second)

	for _, tt := range []struct {
		detail    rag.AdmissionDetail
		initiator string
	}{
		{rag.AdmitRAG, "user"},
		{rag.AdmitDirect, "user"},
		{rag.AdmitScribeRelay, "user"},
		{rag.AdmitIndexing, "system"},
	} {
		t.Run(string(tt.detail), func(t *testing.T) {
			before := len(quota.Requests())
			admitted := admissions(tt.detail, "admitted")

			require.Nil(t, admit(tt.detail))

			requests := quota.Requests()
			require.Len(t, requests, before+1)
			got := requests[before]
			assert.Equal(t, http.MethodPost, got.Method)
			assert.Equal(t, "/v1/admission", got.Path)
			assert.Equal(t, "Bearer "+rag.QuotaKey, got.Authorization)
			assert.Equal(t, "application/json", got.ContentType)
			assert.Equal(t, map[string]interface{}{
				"user":           "instance:alice.example.net",
				"service":        "cozy-stack",
				"service_detail": string(tt.detail),
				"initiator":      tt.initiator,
			}, got.Body, "the request of the contracts, with no model")
			assert.Equal(t, admitted+1, admissions(tt.detail, "admitted"))
		})
	}
}

// The address of the quota service may carry a path, for a gateway that serves
// several services.
func TestAdmitKeepsThePathOfTheQuotaService(t *testing.T) {
	config.UseTestFile(t)
	quota := rag.NewFakeQuotaService(t)
	quota.Use(t, time.Second)
	config.GetConfig().AIQuota.URL += "/quota/"

	require.Nil(t, admit(rag.AdmitRAG))

	require.Len(t, quota.Requests(), 1)
	assert.Equal(t, "/quota/v1/admission", quota.Requests()[0].Path)
}

// The refusals of examples/admission-answer in the contracts, with the message
// the gateway builds from them (examples/refusal).
func TestAdmitReturnsTheRefusal(t *testing.T) {
	config.UseTestFile(t)
	quota := rag.NewFakeQuotaService(t)
	quota.Use(t, time.Second)

	for _, tt := range []struct {
		window, resetsAt string
		retryAfter       int
		message          string
	}{
		{"session", "2026-12-07T10:30:12Z", 7212, "AI usage limit reached: session window. It resets at 2026-12-07T10:30:12Z."},
		{"week", "2026-12-13T23:00:00Z", 291600, "AI usage limit reached: week window. It resets at 2026-12-13T23:00:00Z."},
		{"month", "2026-12-31T23:00:00Z", 1000800, "AI usage limit reached: month window. It resets at 2026-12-31T23:00:00Z."},
		{"year", "2027-03-01T23:00:00Z", 6184800, "AI usage limit reached: year window. It resets at 2027-03-01T23:00:00Z."},
		{"organization", "2026-12-31T23:00:00Z", 1000800, "AI usage limit reached: organization window. It resets at 2026-12-31T23:00:00Z."},
	} {
		t.Run(tt.window, func(t *testing.T) {
			quota.Refuse(tt.window, tt.resetsAt, tt.retryAfter)
			refused := admissions(rag.AdmitRAG, "refused")

			refusal := admit(rag.AdmitRAG)

			require.NotNil(t, refusal)
			assert.Equal(t, tt.window, refusal.Window)
			assert.Equal(t, tt.resetsAt, refusal.ResetsAtString())
			assert.Equal(t, tt.retryAfter, refusal.RetryAfterSeconds)
			assert.Equal(t, tt.message, refusal.Error())
			assert.Regexp(t, regexp.MustCompile(`^AI usage limit reached: (session|week|month|year|organization) window\. It resets at \d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z\.$`), refusal.Error(),
				"the wording the apps parse")
			assert.Equal(t, refused+1, admissions(rag.AdmitRAG, "refused"))
		})
	}
}

// The share of the month kept for background work is a window of the answers
// about system work only.
func TestAdmitRefusesTheIndexingOnTheBackgroundWindow(t *testing.T) {
	config.UseTestFile(t)
	quota := rag.NewFakeQuotaService(t)
	quota.Use(t, time.Second)
	quota.Refuse("background", "2026-12-31T23:00:00Z", 1000800)

	refusal := admit(rag.AdmitIndexing)

	require.NotNil(t, refusal)
	assert.Equal(t, "background", refusal.Window)
	assert.Equal(t, 1000800, refusal.RetryAfterSeconds)
}

// The gateway never refuses background work, so the background window is not in
// a refusal of a user: that answer is not one the contracts allow.
func TestAdmitDoesNotRefuseAUserOnTheBackgroundWindow(t *testing.T) {
	config.UseTestFile(t)
	quota := rag.NewFakeQuotaService(t)
	quota.Use(t, time.Second)
	quota.Refuse("background", "2026-12-31T23:00:00Z", 1000800)
	failed := admissions(rag.AdmitRAG, "error")

	assert.Nil(t, admit(rag.AdmitRAG))
	assert.Equal(t, failed+1, admissions(rag.AdmitRAG, "error"))
}

// Admission must never stop the work because the quota service is down or
// wrong: the call goes on, an error is logged and the counter that an alert
// watches goes up.
func TestAdmitGoesOnWhenTheQuotaServiceDoesNotAnswerWell(t *testing.T) {
	config.UseTestFile(t)
	for _, tt := range []struct {
		name   string
		status int
		body   string
	}{
		{"internal error", http.StatusInternalServerError, `{"error":"internal"}`},
		{"unauthorized", http.StatusUnauthorized, `{"error":"unauthorized"}`},
		{"unavailable", http.StatusServiceUnavailable, `{"status":"unavailable"}`},
		{"rate limited", http.StatusTooManyRequests, `{"error":"rate_limited"}`},
		{"a refusal that is not a 200", http.StatusServiceUnavailable, `{"admitted": false, "refusal": {"window": "week", "resets_at": "2026-12-13T23:00:00Z", "retry_after_seconds": 291600, "timezone": "Europe/Paris"}}`},
		{"not json", http.StatusOK, `<html>proxy error</html>`},
		{"empty", http.StatusOK, ``},
		{"no decision", http.StatusOK, `{}`},
		{"refused without refusal", http.StatusOK, `{"admitted": false, "refusal": null}`},
		{"unknown window", http.StatusOK, `{"admitted": false, "refusal": {"window": "decade", "resets_at": "2026-12-31T23:00:00Z", "retry_after_seconds": 60, "timezone": "Europe/Paris"}}`},
		{"no window", http.StatusOK, `{"admitted": false, "refusal": {"resets_at": "2026-12-31T23:00:00Z", "retry_after_seconds": 60, "timezone": "Europe/Paris"}}`},
		{"no instant", http.StatusOK, `{"admitted": false, "refusal": {"window": "week", "retry_after_seconds": 60, "timezone": "Europe/Paris"}}`},
		{"invalid instant", http.StatusOK, `{"admitted": false, "refusal": {"window": "week", "resets_at": "next monday", "retry_after_seconds": 60, "timezone": "Europe/Paris"}}`},
		{"no delay", http.StatusOK, `{"admitted": false, "refusal": {"window": "week", "resets_at": "2026-12-31T23:00:00Z", "timezone": "Europe/Paris"}}`},
		{"empty delay", http.StatusOK, `{"admitted": false, "refusal": {"window": "week", "resets_at": "2026-12-31T23:00:00Z", "retry_after_seconds": 0, "timezone": "Europe/Paris"}}`},
		// No window lasts that long: such a delay is a mistake of the quota
		// service, and the largest ones would wrap into the past as a duration
		{"delay of years", http.StatusOK, `{"admitted": false, "refusal": {"window": "week", "resets_at": "2026-12-31T23:00:00Z", "retry_after_seconds": 100000000, "timezone": "Europe/Paris"}}`},
		{"delay that overflows a duration", http.StatusOK, `{"admitted": false, "refusal": {"window": "week", "resets_at": "2026-12-31T23:00:00Z", "retry_after_seconds": 9223372036854775807, "timezone": "Europe/Paris"}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			quota := rag.NewFakeQuotaService(t)
			quota.Use(t, time.Second)
			quota.Answer(tt.status, tt.body)
			failed := admissions(rag.AdmitDirect, "error")

			assert.Nil(t, admit(rag.AdmitDirect))

			assert.Len(t, quota.Requests(), 1, "one try, no retry loop")
			assert.Equal(t, failed+1, admissions(rag.AdmitDirect, "error"))
		})
	}
}

func TestAdmitGoesOnWhenTheQuotaServiceIsSlow(t *testing.T) {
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
	quota.Use(t, 100*time.Millisecond)
	failed := admissions(rag.AdmitScribeRelay, "error")

	start := time.Now()
	refusal := admit(rag.AdmitScribeRelay)

	assert.Nil(t, refusal)
	assert.Less(t, time.Since(start), 2*time.Second, "the caller gives up at its deadline")
	assert.Equal(t, failed+1, admissions(rag.AdmitScribeRelay, "error"))
}

func TestAdmitGoesOnWhenTheQuotaServiceIsDown(t *testing.T) {
	config.UseTestFile(t)
	quota := rag.NewFakeQuotaService(t)
	quota.Use(t, time.Second)
	// Nothing listens on that address
	config.GetConfig().AIQuota.URL = "http://127.0.0.1:1"
	failed := admissions(rag.AdmitRAG, "error")

	assert.Nil(t, admit(rag.AdmitRAG))
	assert.Equal(t, failed+1, admissions(rag.AdmitRAG, "error"))
}

// A job that is stopped is not a failure of the quota service: it is not
// counted, so that the alert on the failures does not go off.
func TestAdmitGoesOnWhenTheJobIsStopped(t *testing.T) {
	config.UseTestFile(t)
	quota := rag.NewFakeQuotaService(t)
	quota.Use(t, time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	failed := admissions(rag.AdmitIndexing, "error")

	assert.Nil(t, rag.Admit(ctx, aliceInstance(), rag.TestingLogger(), rag.AdmitIndexing))
	assert.Equal(t, failed, admissions(rag.AdmitIndexing, "error"))
}

// A deployment without quota service is not changed: nothing is asked, and
// nothing is counted.
func TestAdmitAsksNothingWithoutQuotaService(t *testing.T) {
	config.UseTestFile(t)
	quota := rag.NewFakeQuotaService(t)
	quota.Refuse("week", "2026-12-13T23:00:00Z", 291600)
	cfg := config.GetConfig()
	previous := cfg.AIQuota
	cfg.AIQuota = config.AIQuota{}
	t.Cleanup(func() { cfg.AIQuota = previous })
	total := func() float64 {
		return admissions(rag.AdmitRAG, "refused") + admissions(rag.AdmitRAG, "admitted") + admissions(rag.AdmitRAG, "error")
	}
	before := total()

	assert.Nil(t, admit(rag.AdmitRAG))

	assert.Empty(t, quota.Requests())
	assert.Equal(t, before, total())
}

// The key is only for the quota service, and the address can hold a password:
// the error of a call that fails is logged without them.
func TestAdmitDoesNotLogTheKeyNorThePassword(t *testing.T) {
	config.UseTestFile(t)
	cfg := config.GetConfig()
	previous := cfg.AIQuota
	cfg.AIQuota = config.AIQuota{URL: "http://alice:p4ssw0rd@127.0.0.1:1", APIKey: "s3cr3t-key", Timeout: time.Second}
	t.Cleanup(func() { cfg.AIQuota = previous })
	log, entries := capturingLogger(t)

	assert.Nil(t, rag.Admit(context.Background(), aliceInstance(), log, rag.AdmitRAG))

	logged := entries()
	require.NotEmpty(t, logged, "the failure is logged")
	assert.Equal(t, logrus.WarnLevel, logged[0].Level)
	assert.Contains(t, logged[0].Message, "cozy-stack.rag", "it says what was asked")
	for _, entry := range logged {
		line := fmt.Sprint(entry.Message, entry.Data)
		assert.NotContains(t, line, "p4ssw0rd")
		assert.NotContains(t, line, "s3cr3t-key")
	}
}
