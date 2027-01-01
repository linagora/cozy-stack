package middlewares

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/bitwarden"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/oauth"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/crypto"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/golang-jwt/jwt/v5"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNeedInstanceOnAnOldDomain(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	oldDomain := "old-" + t.Name() + ".cozy.example.net"
	inst := setup.GetTestInstance(&lifecycle.Options{
		Domain:    "new-" + t.Name() + ".cozy.example.net",
		OldDomain: oldDomain,
	})

	serve := func(path string, headers ...string) (*httptest.ResponseRecorder, *instance.Instance) {
		var served *instance.Instance
		handler := NeedInstance(func(c echo.Context) error {
			served = GetInstance(c)
			return c.NoContent(http.StatusOK)
		})
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = oldDomain
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		rec := httptest.NewRecorder()
		require.NoError(t, handler(echo.New().NewContext(req, rec)))
		return rec, served
	}
	assertServed := func(t *testing.T, rec *httptest.ResponseRecorder, served *instance.Instance) {
		assert.Equal(t, http.StatusOK, rec.Code)
		require.NotNil(t, served)
		assert.Equal(t, inst.Domain, served.Domain)
		assert.NotNil(t, served.VFS(), "the instance is loaded as on its own domain")
	}
	assertRedirected := func(t *testing.T, path string, headers ...string) {
		rec, served := serve(path, headers...)
		assert.Equal(t, http.StatusPermanentRedirect, rec.Code, path)
		assert.Equal(t, "https://"+inst.Domain+path, rec.Header().Get("Location"), path)
		assert.Nil(t, served, path)
	}

	passToken, err := bitwarden.CreateAccessJWT(inst, &oauth.Client{
		ClientID:   "fictional-pass-client",
		SoftwareID: "registry://" + consts.PassSlug,
	})
	require.NoError(t, err)

	t.Run("serves the bitwarden API", func(t *testing.T) {
		rec, served := serve("/bitwarden/api/sync")
		assertServed(t, rec, served)
	})

	t.Run("serves the other calls of a password manager", func(t *testing.T) {
		rec, served := serve("/settings/instance", echo.HeaderAuthorization, "Bearer "+passToken)
		assertServed(t, rec, served)
	})

	t.Run("serves the realtime websockets, which cannot follow a redirect", func(t *testing.T) {
		for _, path := range []string{"/realtime/", "/sharings/drives/fictional-drive/realtime"} {
			rec, served := serve(path, echo.HeaderUpgrade, "websocket")
			assertServed(t, rec, served)
		}
	})

	t.Run("redirects an upgrade on another route", func(t *testing.T) {
		for _, path := range []string{"/settings/instance", "/move/importing/realtime", "/sharings/drives/a/b/realtime"} {
			assertRedirected(t, path, echo.HeaderUpgrade, "websocket")
		}
	})

	t.Run("redirects the token of another client, which learns the new domain", func(t *testing.T) {
		sharingToken, err := inst.MakeJWT(consts.AccessTokenAudience, "fictional-sharing-client",
			consts.Files, "", time.Now())
		require.NoError(t, err)
		assertRedirected(t, "/sharings/fictional/io.cozy.files", echo.HeaderAuthorization, "Bearer "+sharingToken)
	})

	t.Run("redirects a password manager token not signed by the instance", func(t *testing.T) {
		forged, err := crypto.NewJWT(crypto.GenerateRandomBytes(64), permission.Claims{
			RegisteredClaims: jwt.RegisteredClaims{
				Audience: jwt.ClaimStrings{consts.AccessTokenAudience},
				Issuer:   inst.Domain,
				Subject:  "fictional-pass-client",
			},
			Scope: oauth.BuildLinkedAppScope(consts.PassSlug),
		})
		require.NoError(t, err)
		assertRedirected(t, "/settings/instance", echo.HeaderAuthorization, "Bearer "+forged)
	})

	t.Run("redirects the other routes", func(t *testing.T) {
		for _, path := range []string{"/settings/instance?x=1", "/bitwardenless", "/"} {
			assertRedirected(t, path)
		}
	})
}
