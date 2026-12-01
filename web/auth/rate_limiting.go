package auth

import (
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/limits"
)

// LoginRateExceeded blocks the logins for one hour after too many failed
// attempts. The instance is not blocked, as anyone can send these attempts.
func LoginRateExceeded(i *instance.Instance) {
	i.Logger().WithNamespace("rate_limiting").
		Warn("Logins were blocked because of too many login failed attempts")
	i.BlockLogin()
}

// CountFailedPassphrase counts a wrong passphrase, and blocks the logins past
// the limit. Every check of the passphrase must call it.
func CountFailedPassphrase(i *instance.Instance) {
	// A failure during the block must not make it longer
	if i.IsLoginBlocked() {
		return
	}
	err := config.GetRateLimiter().CheckRateLimit(i, limits.AuthType)
	if limits.IsLimitReachedOrExceeded(err) {
		LoginRateExceeded(i)
	}
}

// CountFailedTwoFactor counts a wrong 2FA passcode. Each time the limit is
// passed, the count restarts, and too many restarts block the logins. Every
// check of a 2FA passcode must call it.
func CountFailedTwoFactor(i *instance.Instance) {
	if i.IsLoginBlocked() {
		return
	}
	if config.GetRateLimiter().CheckRateLimit(i, limits.TwoFactorType) == limits.ErrRateLimitExceeded {
		TwoFactorRateExceeded(i)
	}
}

// TwoFactorRateExceeded restarts the count of wrong 2FA passcodes, and blocks
// the logins after too many restarts. It sends no new passcode: a passcode
// only validates with the token returned to the client that asked for it, so
// only the handlers send them.
func TwoFactorRateExceeded(i *instance.Instance) {
	err := config.GetRateLimiter().CheckRateLimit(i, limits.TwoFactorGenerationType)
	if limits.IsLimitReachedOrExceeded(err) {
		TwoFactorGenerationExceeded(i)
		return
	}
	config.GetRateLimiter().ResetCounter(i, limits.TwoFactorType)
}

// TwoFactorGenerationExceeded blocks the logins for one hour after too many
// wrong 2FA passcodes
func TwoFactorGenerationExceeded(i *instance.Instance) {
	i.Logger().WithNamespace("rate_limiting").
		Warn("Logins were blocked because of too many 2FA passcode generations")
	i.BlockLogin()
}
