package config

import (
	"errors"
	"net/url"
	"time"

	"github.com/spf13/viper"
)

// defaultAIQuotaTimeout is how long the stack waits for the quota service
// before it lets the work go on: admission is on the path of every request a
// user makes.
const defaultAIQuotaTimeout = 500 * time.Millisecond

// AIQuota is the quota service of the AI usage of the deployment. Before it
// calls openRAG for a user, and before an indexing batch, the stack asks it
// whether the user may still consume. Without a URL, the stack asks nothing.
type AIQuota struct {
	URL    string
	APIKey string
	// Timeout bounds the wait for an answer. When it is over, the work goes on.
	Timeout time.Duration
}

func makeAIQuota(v *viper.Viper) (AIQuota, error) {
	raw := v.GetString("ai_quota.url")
	if raw == "" {
		return AIQuota{}, nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		// Not the URL itself, which can hold a password
		return AIQuota{}, errors.New("invalid ai_quota.url config")
	}
	key := v.GetString("ai_quota.api_key")
	if key == "" {
		return AIQuota{}, errors.New("ai_quota.url is set without ai_quota.api_key")
	}
	timeout := defaultAIQuotaTimeout
	if s := v.GetString("ai_quota.timeout"); s != "" {
		timeout, err = time.ParseDuration(s)
		if err != nil || timeout <= 0 {
			return AIQuota{}, errors.New("invalid ai_quota.timeout config")
		}
	}
	return AIQuota{URL: raw, APIKey: key, Timeout: timeout}, nil
}
