package bitwarden

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/pkg/assets/statik"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/i18n"
	"github.com/cozy/cozy-stack/pkg/limits"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/cozy/cozy-stack/web/auth"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWrongPassphrasesAreCounted(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	po := statik.GetAsset("/locales/en.po")
	require.NotNil(t, po)
	i18n.LoadLocale("en", "", po.GetData())
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance(&lifecycle.Options{Passphrase: "cozy"})

	old := limits.GetMaximumLimit(limits.AuthType)
	limits.SetMaximumLimit(limits.AuthType, 1)
	t.Cleanup(func() { limits.SetMaximumLimit(limits.AuthType, old) })

	connect := func(password string) *httptest.ResponseRecorder {
		form := url.Values{"grant_type": {"password"}, "password": {password}}
		req := httptest.NewRequest(http.MethodPost, "/bitwarden/identity/connect/token", strings.NewReader(form.Encode()))
		req.Header.Set(echo.HeaderContentType, echo.MIMEApplicationForm)
		rec := httptest.NewRecorder()
		c := echo.New().NewContext(req, rec)
		c.Set("instance", inst)
		require.NoError(t, getInitialCredentials(c))
		return rec
	}
	isBlocked := func() bool {
		reloaded, err := instance.Get(inst.Domain)
		require.NoError(t, err)
		require.False(t, reloaded.Blocked)
		return reloaded.IsLoginBlocked()
	}

	// A missing passphrase is not a guess.
	for range 3 {
		assert.Equal(t, http.StatusUnauthorized, connect("").Code)
	}
	assert.Equal(t, http.StatusUnauthorized, connect("wrong").Code)
	assert.False(t, isBlocked())
	assert.Equal(t, http.StatusUnauthorized, connect("wrong").Code)
	assert.True(t, isBlocked())
	res := connect("cozy")
	assert.Equal(t, http.StatusUnauthorized, res.Code)
	assert.Contains(t, res.Body.String(), inst.Translate(auth.LoginBlockedErrorKey))
	assert.NotContains(t, res.Body.String(), auth.LoginBlockedErrorKey)
}
