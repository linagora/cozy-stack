package rag

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	build "github.com/cozy/cozy-stack/pkg/config"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/cozy/cozy-stack/pkg/metrics"
)

// AdmissionDetail is the service detail of an admission request: the feature of
// the stack that a user is about to consume, as services.yaml of the quota
// service contracts lists them.
type AdmissionDetail string

const (
	// AdmitRAG is a question of the assistant over the documents of the user.
	AdmitRAG AdmissionDetail = "cozy-stack.rag"
	// AdmitDirect is a question of the assistant without the documents, which
	// Scribe of Drive uses too.
	AdmitDirect AdmissionDetail = "cozy-stack.direct"
	// AdmitScribeRelay is a request relayed on POST /ai/v1/chat/completions,
	// which Scribe of Twake Chat uses.
	AdmitScribeRelay AdmissionDetail = "cozy-stack.scribe-relay"
	// AdmitIndexing is a batch of the indexing: background work, that no
	// action of a person started.
	AdmitIndexing AdmissionDetail = "cozy-stack.indexing"
)

// Who started the work, as the quota service is told: a person's action (`user`),
// or not (`system`).
const (
	initiatorUser   = "user"
	initiatorSystem = "system"
)

// The outcomes of the question to the quota service, as the metric counts them.
const (
	outcomeAdmitted = "admitted"
	outcomeRefused  = "refused"
	outcomeError    = "error"
)

func (d AdmissionDetail) initiator() string {
	if d == AdmitIndexing {
		return initiatorSystem
	}
	return initiatorUser
}

// RefusalType is the type of the error that tells a user their quota is spent:
// in the `error` event of the chat, and in the body of the 429 of the relay.
const RefusalType = "ai_quota_exceeded"

// RefusalError is the refusal the quota service answers when the user may not
// consume for now. It is an error, with the message that the contracts fix, so
// that an app can read the window and the reset time from it.
type RefusalError struct {
	// Window is the window that blocks (`session`, `week`, `month`, `year` or
	// `organization`; `background` for work no person started). When several
	// block, the quota service names the one that resets last.
	Window string `json:"window"`
	// ResetsAt is when the window resets.
	ResetsAt time.Time `json:"resets_at"`
	// RetryAfterSeconds is the time from the answer to ResetsAt, rounded up, at
	// least 1: it does not depend on the clock of the stack.
	RetryAfterSeconds int `json:"retry_after_seconds"`
}

// ResetsAtString is the reset time as the quota service writes it: RFC 3339,
// UTC, whole seconds.
func (r *RefusalError) ResetsAtString() string {
	return r.ResetsAt.UTC().Format(time.RFC3339)
}

// Error is the message of the contracts, which the apps parse:
// `AI usage limit reached: <window> window. It resets at <resets_at>.`
func (r *RefusalError) Error() string {
	return fmt.Sprintf("AI usage limit reached: %s window. It resets at %s.", r.Window, r.ResetsAtString())
}

// maxRetryAfterSeconds is more than any window lasts: the user's own year is the
// longest. A longer delay is a mistake of the quota service, and as a duration
// it could overflow into the past, where whatever waits that long before it
// asks again would not wait at all.
const maxRetryAfterSeconds = 400 * 24 * 60 * 60

// validFor tells whether the refusal is one the contracts allow for the work:
// the gateway never refuses background work, so `background` is the window of
// an answer about system work only.
func (r *RefusalError) validFor(detail AdmissionDetail) bool {
	switch r.Window {
	case "session", "week", "month", "year", "organization":
	case "background":
		if detail.initiator() != initiatorSystem {
			return false
		}
	default:
		return false
	}
	return !r.ResetsAt.IsZero() && r.RetryAfterSeconds >= 1 && r.RetryAfterSeconds <= maxRetryAfterSeconds
}

type admissionRequest struct {
	User          string `json:"user"`
	Service       string `json:"service"`
	ServiceDetail string `json:"service_detail"`
	Initiator     string `json:"initiator"`
}

type admissionAnswer struct {
	Admitted *bool         `json:"admitted"`
	Refusal  *RefusalError `json:"refusal"`
}

// maxAdmissionBody bounds what is read of an answer: it is a few lines of JSON.
const maxAdmissionBody = 64 << 10

// admissionHTTPClient calls the quota service. The deadline of a request is
// the timeout of the configuration, set on its context. It does not follow
// redirects: the address of the configuration is the one to call, with its key.
var admissionHTTPClient = &http.Client{
	Transport: &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		TLSHandshakeTimeout: 5 * time.Second,
		MaxIdleConnsPerHost: 4,
		IdleConnTimeout:     90 * time.Second,
		ForceAttemptHTTP2:   true,
	},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// Admit asks the quota service of the deployment whether the instance may still
// consume what detail says, and returns its refusal. It returns nil, and the
// work goes on, when the quota service admits it, when none is configured, and
// when it does not answer in time or does not answer well (an error, or an
// answer the contracts do not allow): a failure of the quota service must not
// stop the users, so it is logged and counted (ai_admission_requests_total,
// outcome "error"), and the request is not tried again. A request that is
// stopped, as the job or the client goes away, is no failure of the quota
// service: it is neither counted nor logged as one.
//
// A request that carries the key of the user to a provider (see
// hasTheKeyOfTheUser) is not asked about: the caller does not call Admit for
// it. An override without a key does not carry it, and is asked about.
func Admit(ctx context.Context, inst *instance.Instance, log logger.Logger, detail AdmissionDetail) *RefusalError {
	cfg := config.GetConfig().AIQuota
	if cfg.URL == "" {
		return nil
	}
	refusal, err := askAdmission(ctx, cfg, InstanceUser(inst), detail)
	switch {
	case ctx.Err() != nil:
		// The job is stopped, not the quota service: nothing to alert on
		log.Debugf("AI quota: admission for %s given up: %s", detail, ctx.Err())
		return nil
	case err != nil:
		log.Warnf("AI quota: no valid admission for %s, going on: %s", detail, err)
		countAdmission(detail, outcomeError)
		return nil
	case refusal != nil:
		countAdmission(detail, outcomeRefused)
		return refusal
	default:
		countAdmission(detail, outcomeAdmitted)
		return nil
	}
}

func countAdmission(detail AdmissionDetail, outcome string) {
	metrics.AIQuotaAdmissions.WithLabelValues(string(detail), outcome).Inc()
}

// askAdmission makes the request, once: a refusal is returned as such, and an
// answer that is not valid is an error.
func askAdmission(ctx context.Context, cfg config.AIQuota, user string, detail AdmissionDetail) (*RefusalError, error) {
	ctx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()

	body, err := json.Marshal(admissionRequest{
		User:          user,
		Service:       "cozy-stack",
		ServiceDetail: string(detail),
		Initiator:     detail.initiator(),
	})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(cfg.URL, "/")+"/v1/admission", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", build.UserAgent())

	res, err := admissionHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxAdmissionBody))
		return nil, fmt.Errorf("status code: %d", res.StatusCode)
	}
	var answer admissionAnswer
	if err := json.NewDecoder(io.LimitReader(res.Body, maxAdmissionBody)).Decode(&answer); err != nil {
		return nil, fmt.Errorf("invalid answer: %w", err)
	}
	switch {
	case answer.Admitted == nil:
		return nil, fmt.Errorf("invalid answer: no admitted")
	case *answer.Admitted:
		return nil, nil
	case answer.Refusal == nil || !answer.Refusal.validFor(detail):
		return nil, fmt.Errorf("invalid answer: refused with no valid refusal")
	}
	return answer.Refusal, nil
}
