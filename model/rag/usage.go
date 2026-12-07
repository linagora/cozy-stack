package rag

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	build "github.com/cozy/cozy-stack/pkg/config"
	"github.com/cozy/cozy-stack/pkg/config/config"
)

// ErrNoQuotaService is returned when the deployment has no quota service.
var ErrNoQuotaService = errors.New("no quota service is configured")

// ErrNoOwner is returned when the instance does not say who its owner is, in a
// way the quota service can read.
var ErrNoOwner = errors.New("the instance has no email to name its owner")

// ErrUnknownOwner is returned when the quota service does not know the owner of
// the instance.
var ErrUnknownOwner = errors.New("the quota service does not know the owner of the instance")

// maxUsageBody bounds the answer of the quota service: the usage is a few
// kilobytes of JSON.
const maxUsageBody = 1 << 20

// emailIdentifier is the form of a typed identifier of an email address, as the
// quota service reads it: `email:` and an address, which has no space and
// exactly one `@`.
var emailIdentifier = regexp.MustCompile(`^email:[^\s@]+@[^\s@]+$`)

// ownerIdentifier names the owner of the instance to the quota service: the
// person the instance belongs to is the one who has the quota.
func ownerIdentifier(inst *instance.Instance) (string, error) {
	identifier := "email:" + inst.Email
	if inst.Email == "" || len(identifier) > 320 || !emailIdentifier.MatchString(identifier) {
		return "", ErrNoOwner
	}
	return identifier, nil
}

// Usage reads what the owner of the instance has used of their AI quota, in
// the session, the week, the month and the year, as the quota service gives it:
// the body of `GET /v1/me/usage`, which the caller passes on as it is. The stack
// asks with its own key, and names the owner of the instance, never anybody a
// client says. The call is made once, and gives up when timeout is over.
func Usage(ctx context.Context, inst *instance.Instance, timeout time.Duration) ([]byte, error) {
	cfg := config.GetConfig().AIQuota
	if cfg.URL == "" {
		return nil, ErrNoQuotaService
	}
	owner, err := ownerIdentifier(inst)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(cfg.URL, "/")+"/v1/me/usage", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	req.Header.Set("X-Twake-On-Behalf-Of", owner)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", build.UserAgent())

	res, err := quotaHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxAdmissionBody))
		return nil, ErrUnknownOwner
	default:
		// Only the status is kept, for the logs: the body of an error says
		// nothing the Settings app could use
		_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxAdmissionBody))
		return nil, fmt.Errorf("status code: %d", res.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxUsageBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxUsageBody {
		return nil, errors.New("the answer is too large")
	}
	if !json.Valid(body) {
		return nil, errors.New("the answer is not JSON")
	}
	return body, nil
}
