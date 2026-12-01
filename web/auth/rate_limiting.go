package auth

import (
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/limits"
)

// blockLogin blocks the logins for one hour. The instance is not blocked, as
// anyone can send failed attempts.
func blockLogin(i *instance.Instance, reason string) {
	i.Logger().WithNamespace("rate_limiting").
		Warnf("Logins were blocked because of too many %s", reason)
	i.BlockLogin()
}

// loginError returns the message for a failed login: the given one, unless the
// logins are blocked.
func loginError(i *instance.Instance, message string) string {
	if i.IsLoginBlocked() {
		return i.Translate(LoginBlockedErrorKey)
	}
	return message
}

// CountFailedPassphrase counts a wrong passphrase, and blocks the logins past
// the limit. It returns the message to send: the given one, or that the logins
// are blocked. Every check of the passphrase must call it.
func CountFailedPassphrase(i *instance.Instance, message string) string {
	// A failure during the block must not make it longer
	if !i.IsLoginBlocked() {
		err := config.GetRateLimiter().CheckRateLimit(i, limits.AuthType)
		if limits.IsLimitReachedOrExceeded(err) {
			blockLogin(i, "failed login attempts")
		}
	}
	return loginError(i, message)
}

// CountFailedTwoFactor counts a wrong 2FA passcode. Each time the limit is
// passed, the count restarts, and too many restarts block the logins. It sends
// no new passcode: a passcode only validates with the token returned to the
// client that asked for it, so only the handlers send them. It returns the
// message to send, as CountFailedPassphrase. Every check of a 2FA passcode must
// call it.
func CountFailedTwoFactor(i *instance.Instance, token []byte, message string) string {
	// Without the token given after the first factor, no passcode is right
	if i.IsLoginBlocked() || !i.IsTwoFactorToken(token) {
		return loginError(i, message)
	}
	limiter := config.GetRateLimiter()
	if limiter.CheckRateLimit(i, limits.TwoFactorType) == limits.ErrRateLimitExceeded {
		err := limiter.CheckRateLimit(i, limits.TwoFactorGenerationType)
		if limits.IsLimitReachedOrExceeded(err) {
			blockLogin(i, "wrong 2FA passcodes")
		} else {
			limiter.ResetCounter(i, limits.TwoFactorType)
		}
	}
	return loginError(i, message)
}
