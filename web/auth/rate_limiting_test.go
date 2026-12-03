package auth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cozy/cozy-stack/model/bitwarden/settings"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/instancepatch"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/limits"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setTestLimit(t *testing.T, ct limits.CounterType, limit int64) {
	old := limits.GetMaximumLimit(ct)
	limits.SetMaximumLimit(ct, limit)
	t.Cleanup(func() { limits.SetMaximumLimit(ct, old) })
}

func TestSessionCodeCountsFailures(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)

	tryToken := func(inst *instance.Instance, passphrase, token, passcode string) canCreateSessionCodeResult {
		body := `{"passphrase":"` + passphrase + `","two_factor_token":"` + token + `","two_factor_passcode":"` + passcode + `"}`
		req := httptest.NewRequest(http.MethodPost, "/auth/session_code", strings.NewReader(body))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
		c := echo.New().NewContext(req, httptest.NewRecorder())
		c.Set("instance", inst)
		result, _ := canCreateSessionCode(c, inst)
		return result
	}
	tryCode := func(inst *instance.Instance, passphrase, passcode string) canCreateSessionCodeResult {
		return tryToken(inst, passphrase, "dG9rZW4=", passcode)
	}
	// Only the logins are blocked, never the instance.
	isBlocked := func(inst *instance.Instance) bool {
		reloaded, err := instance.Get(inst.Domain)
		require.NoError(t, err)
		require.False(t, reloaded.Blocked)
		return reloaded.IsLoginBlocked()
	}
	// endBlock does as if one hour has passed.
	endBlock := func(inst *instance.Instance) {
		config.GetConfig().CacheStorage.Clear("login-blocked:" + inst.Domain)
		for _, ct := range []limits.CounterType{limits.AuthType, limits.TwoFactorType, limits.TwoFactorGenerationType} {
			config.GetRateLimiter().ResetCounter(inst, ct)
		}
	}

	t.Run("Passphrase", func(t *testing.T) {
		setTestLimit(t, limits.AuthType, 1)
		setup := testutils.NewSetup(t, t.Name())
		inst := setup.GetTestInstance(&lifecycle.Options{Passphrase: "MyPassphrase", KdfIterations: 5000, Key: "xxx"})

		assert.ErrorIs(t, instance.CheckPassphrase(inst, []byte("wrong")), instance.ErrInvalidPassphrase)
		assert.False(t, isBlocked(inst))
		assert.Equal(t, cannotCreateSessionCode, tryCode(inst, "wrong", ""))
		assert.True(t, isBlocked(inst))

		assert.Equal(t, cannotCreateSessionCode, tryCode(inst, "MyPassphrase", ""))
		params := lifecycle.PassParameters{Pass: []byte("MyNewPassphrase"), Iterations: 5000, Key: "xxx"}
		assert.ErrorIs(t, lifecycle.UpdatePassphrase(inst, []byte("MyPassphrase"), "", nil, params), instance.ErrLoginBlocked)
		// The passphrase is not accepted as its own hint either.
		setting, err := settings.Get(inst)
		require.NoError(t, err)
		assert.ErrorIs(t, lifecycle.CheckHint(inst, setting, "MyPassphrase"), instance.ErrLoginBlocked)

		// The failures during the block don't count.
		config.GetRateLimiter().ResetCounter(inst, limits.AuthType)
		assert.Equal(t, cannotCreateSessionCode, tryCode(inst, "wrong", ""))
		assert.Equal(t, cannotCreateSessionCode, tryCode(inst, "wrong", ""))
		// An admin can end the block.
		unblocked := false
		require.NoError(t, instancepatch.Apply(inst, &lifecycle.Options{Blocked: &unblocked}))
		assert.Equal(t, cannotCreateSessionCode, tryCode(inst, "wrong", ""))
		assert.False(t, isBlocked(inst))

		endBlock(inst)
		assert.Equal(t, allowedToCreateSessionCode, tryCode(inst, "MyPassphrase", ""))
	})

	t.Run("TwoFactor", func(t *testing.T) {
		// The second wrong passcode passes the limit, and blocks the logins.
		setTestLimit(t, limits.TwoFactorType, 1)
		setup := testutils.NewSetup(t, t.Name())
		inst := setup.GetTestInstance(&lifecycle.Options{Passphrase: "MyPassphrase", KdfIterations: 5000, Key: "xxx"})
		require.NoError(t, lifecycle.UpdateAuthMode(inst, instance.TwoFactorMail))

		token, passcode, err := inst.GenerateTwoFactorSecrets()
		require.NoError(t, err)
		wrong := "000000"
		if passcode == wrong {
			wrong = "111111"
		}
		try := func(token, code string) {
			assert.Equal(t, need2FAToCreateSessionCode, tryToken(inst, "MyPassphrase", token, code))
		}

		// The request without a code only asks for one: it is not counted. With a
		// token that this instance has not given, no code can be right.
		try(string(token), "")
		try("dG9rZW4=", wrong)
		try("dG9rZW4=", wrong)
		try(string(token), wrong)
		assert.False(t, isBlocked(inst))
		try(string(token), wrong)
		assert.True(t, isBlocked(inst))
		assert.False(t, inst.ValidateTwoFactorPasscode(token, passcode))

		// The failures during the block don't count.
		config.GetRateLimiter().ResetCounter(inst, limits.TwoFactorType)
		config.GetRateLimiter().ResetCounter(inst, limits.TwoFactorGenerationType)
		inst.ValidateTwoFactorPasscode(token, wrong)
		inst.ValidateTwoFactorPasscode(token, wrong)
		config.GetConfig().CacheStorage.Clear("login-blocked:" + inst.Domain)
		inst.ValidateTwoFactorPasscode(token, wrong)
		assert.False(t, isBlocked(inst))

		endBlock(inst)
		assert.True(t, inst.ValidateTwoFactorPasscode(token, passcode))
	})

	t.Run("TwoFactorWrongCodesSendNoMail", func(t *testing.T) {
		// The wrong passcodes don't send a new passcode, so the passcode the
		// client was given still validates with its token.
		setup := testutils.NewSetup(t, t.Name())
		inst := setup.GetTestInstance(&lifecycle.Options{Passphrase: "MyPassphrase", KdfIterations: 5000, Key: "xxx"})
		require.NoError(t, lifecycle.UpdateAuthMode(inst, instance.TwoFactorMail))
		token, passcode, err := inst.GenerateTwoFactorSecrets()
		require.NoError(t, err)
		wrong := "000000"
		if passcode == wrong {
			wrong = "111111"
		}

		mails := func() int {
			var jobs []*job.Job
			require.NoError(t, couchdb.GetAllDocs(inst, consts.Jobs, nil, &jobs))
			n := 0
			for _, j := range jobs {
				if j.WorkerType == "sendmail" {
					n++
				}
			}
			return n
		}
		before := mails()

		assert.Equal(t, need2FAToCreateSessionCode, tryToken(inst, "MyPassphrase", string(token), wrong))
		assert.Equal(t, need2FAToCreateSessionCode, tryToken(inst, "MyPassphrase", string(token), wrong))
		assert.False(t, isBlocked(inst))
		assert.Equal(t, before, mails(), "no passcode the client cannot use was sent")
		assert.Equal(t, allowedToCreateSessionCode, tryToken(inst, "MyPassphrase", string(token), passcode))
	})

	t.Run("TwoFactorBlocksTheInstance", func(t *testing.T) {
		// The third wrong passcode in the month blocks the instance, until an
		// admin unblocks it.
		setTestLimit(t, limits.TwoFactorGenerationType, 2)
		setup := testutils.NewSetup(t, t.Name())
		inst := setup.GetTestInstance(&lifecycle.Options{Passphrase: "MyPassphrase", KdfIterations: 5000, Key: "xxx"})
		require.NoError(t, lifecycle.UpdateAuthMode(inst, instance.TwoFactorMail))
		token, passcode, err := inst.GenerateTwoFactorSecrets()
		require.NoError(t, err)
		wrong := "000000"
		if passcode == wrong {
			wrong = "111111"
		}
		reload := func() *instance.Instance {
			reloaded, err := instance.Get(inst.Domain)
			require.NoError(t, err)
			return reloaded
		}

		assert.False(t, inst.ValidateTwoFactorPasscode(token, wrong))
		assert.False(t, inst.ValidateTwoFactorPasscode(token, wrong))
		assert.False(t, reload().Blocked)
		assert.False(t, inst.ValidateTwoFactorPasscode(token, wrong))
		blocked := reload()
		assert.True(t, blocked.Blocked)
		assert.Equal(t, instance.BlockedLoginFailed.Code, blocked.BlockingReason)

		// The counts restart with the unblock, so one more wrong code is fine.
		unblocked := false
		require.NoError(t, instancepatch.Apply(blocked, &lifecycle.Options{Blocked: &unblocked}))
		inst = reload()
		assert.False(t, inst.Blocked)
		assert.False(t, inst.ValidateTwoFactorPasscode(token, wrong))
		assert.False(t, reload().Blocked)
		assert.True(t, inst.ValidateTwoFactorPasscode(token, passcode))
	})
}
