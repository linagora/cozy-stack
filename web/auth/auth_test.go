// spec package is introduced to avoid circular dependencies since this
// particular test requires to depend on routing directly to expose the API and
// the APP server.
package auth_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/app"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/oauth"
	oidcbinding "github.com/cozy/cozy-stack/model/oidc/binding"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/session"
	"github.com/cozy/cozy-stack/model/stack"
	"github.com/cozy/cozy-stack/pkg/assets/dynamic"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/couchdb/revision"
	"github.com/cozy/cozy-stack/pkg/crypto"
	"github.com/cozy/cozy-stack/pkg/limits"
	"github.com/cozy/cozy-stack/pkg/lock"
	"github.com/cozy/cozy-stack/pkg/metadata"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/cozy/cozy-stack/web"
	"github.com/cozy/cozy-stack/web/apps"
	"github.com/cozy/cozy-stack/web/auth"
	"github.com/cozy/cozy-stack/web/errors"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/gavv/httpexpect/v2"
	"github.com/golang-jwt/jwt/v5"
	"github.com/labstack/echo/v4"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const domain = "cozy.example.net"

func TestLockOAuthClientFailure(t *testing.T) {
	config.UseTestFile(t)
	conf := config.GetConfig()
	previousLock := conf.Lock
	t.Cleanup(func() { conf.Lock = previousLock })
	redisClient := redis.NewClient(&redis.Options{})
	require.NoError(t, redisClient.Close())
	conf.Lock = lock.New(redisClient)

	unlock, err := auth.LockOAuthClient(&instance.Instance{Domain: domain}, "client")
	require.ErrorIs(t, err, redis.ErrClosed)
	require.Nil(t, unlock)
}

func TestAuth(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	var JWTSecret = []byte("foobar")

	var sessionID string

	var clientID string
	var clientSecret string
	var registrationToken string
	var altClientID string
	var altRegistrationToken string
	var csrfToken string
	var code string
	var refreshToken string

	config.UseTestFile(t)
	conf := config.GetConfig()
	conf.Assets = "../../assets"
	conf.DeprecatedApps = config.DeprecatedAppsCfg{
		Apps: []config.DeprecatedApp{
			{
				SoftwareID: "github.com/some-deprecated-app",
				Name:       "some-deprecated-app",
				StoreURLs: map[string]string{
					// Must test "market://" url
					"android": "market://some-market-url",
					"iphone":  "https://some-basic-url",
				},
			},
		},
	}

	conf.Authentication = make(map[string]interface{})
	confAuth := make(map[string]interface{})
	confAuth["jwt_secret"] = base64.StdEncoding.EncodeToString(JWTSecret)
	conf.Authentication[config.DefaultInstanceContext] = confAuth

	_ = web.LoadSupportedLocales()
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())

	testInstance := setup.GetTestInstance(&lifecycle.Options{
		Domain:        domain,
		Email:         "test@spam.cozycloud.cc",
		Passphrase:    "MyPassphrase",
		KdfIterations: 5000,
		Key:           "xxx",
	})

	ts := setup.GetTestServer("/test", fakeAPI, func(r *echo.Echo) *echo.Echo {
		handler, err := web.CreateSubdomainProxy(r, &stack.Services{}, apps.Serve)
		require.NoError(t, err, "Cant start subdomain proxy")
		return handler
	})
	ts.Config.Handler.(*echo.Echo).HTTPErrorHandler = errors.ErrorHandler

	require.NoError(t, dynamic.InitDynamicAssetFS(config.FsURL().String()), "Could not init dynamic FS")

	t.Run("InstanceBlocked", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		// Block the instance
		testInstance.Blocked = true
		require.NoError(t, instance.Update(testInstance))

		e.GET("/auth/login").
			WithHost(testInstance.Domain).
			Expect().Status(http.StatusServiceUnavailable)

		// Trying with a Accept: text/html header to simulate a browser
		body := e.GET("/auth/login").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8").
			Expect().Status(http.StatusServiceUnavailable).
			Body()

		body.Contains("<title>Twake Workplace</title>")
		body.Contains("Your Twake has been blocked</h1>")

		// Unblock the instance
		testInstance.Blocked = false
		_ = instance.Update(testInstance)
	})

	t.Run("IsLoggedInWhenNotLoggedIn", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/test").
			WithHost(domain).
			Expect().Status(200).
			Text(httpexpect.ContentOpts{MediaType: "text/plain"}).
			Equal("who_are_you")
	})

	t.Run("HomeWhenNotLoggedIn", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/").
			WithHost(domain).
			WithRedirectPolicy(httpexpect.DontFollowRedirects).
			Expect().Status(303).
			Header("Location").Equal("https://cozy.example.net/auth/login")
	})

	t.Run("HomeWhenNotLoggedInWithJWT", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/").WithQuery("jwt", "foobar").
			WithHost(domain).
			WithRedirectPolicy(httpexpect.DontFollowRedirects).
			Expect().Status(303).
			Header("Location").Equal("https://cozy.example.net/auth/login?jwt=foobar")
	})

	t.Run("ShowLoginPage", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/auth/login").
			WithHost(domain).
			Expect().Status(200).
			Text(httpexpect.ContentOpts{MediaType: "text/html"}).
			Contains("Log in")
	})

	t.Run("ShowLoginPageWithRedirectBadURL", func(t *testing.T) {
		testsRedirect := []string{" ", "foo.bar", "ftp://sub." + domain + "/foo"}

		for _, test := range testsRedirect {
			t.Run(test, func(t *testing.T) {
				e := testutils.CreateTestClient(t, ts.URL)

				e.GET("/auth/login").WithQuery("redirect", test).
					WithHost(domain).
					Expect().Status(400).
					Text(httpexpect.ContentOpts{MediaType: "text/plain"}).Contains("bad url")
			})
		}
	})

	t.Run("ShowLoginPageWithRedirectXSS", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/auth/login").WithQuery("redirect", "https://sub."+domain+"/<script>alert('foo')</script>").
			WithHost(domain).
			Expect().Status(200).
			Text(httpexpect.ContentOpts{MediaType: "text/html"}).
			Contains("%3Cscript%3Ealert%28%27foo%27%29%3C/script%3E").
			NotContains("<script>")
	})

	t.Run("ShowLoginPageWithRedirectFragment", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/auth/login").WithQuery("redirect", "https://"+domain+"/auth/authorize#myfragment").
			WithHost(domain).
			Expect().Status(200).
			Text(httpexpect.ContentOpts{MediaType: "text/html"}).
			NotContains("myfragment").
			Contains(`<input id="redirect" type="hidden" name="redirect" value="https://cozy.example.net/auth/authorize#=" />`)
	})

	t.Run("ShowLoginPageWithRedirectSuccess", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/auth/login").WithQuery("redirect", "https://sub."+domain+"/foo/bar?query=foo#myfragment").
			WithHost(domain).
			Expect().Status(200).
			Text(httpexpect.ContentOpts{MediaType: "text/html"}).
			Contains(`<input id="redirect" type="hidden" name="redirect" value="https://sub.cozy.example.net/foo/bar?query=foo#myfragment" />`)
	})

	t.Run("LoginWithoutCSRFToken", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.POST("/auth/login").WithFormField("passphrase", "MyPassphrase").
			WithHost(domain).
			Expect().Status(400)
	})

	t.Run("MagicLinkNotAvailable", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		token := getLoginCSRFToken(e)

		e.POST("/auth/magic_link").
			WithHost(domain).
			WithHeader("Accept", "application/json").
			WithCookie("__Host-_csrf", token).
			WithFormField("csrf_token", token).
			Expect().Status(400).
			Body().Contains("magic link is not available on this instance")
	})

	t.Run("LoginWithBadPassphrase", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		token := getLoginCSRFToken(e)

		e.POST("/auth/login").
			WithHost(domain).
			WithCookie("__Host-_csrf", token).
			WithFormField("csrf_token", token).
			WithFormField("passphrase", "Nope").
			Expect().Status(401)
	})

	t.Run("LoginWithGoodPassphrase", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		token := getLoginCSRFToken(e)

		res := e.POST("/auth/login").
			WithHost(domain).
			WithRedirectPolicy(httpexpect.DontFollowRedirects).
			WithCookie("__Host-_csrf", token).
			WithFormField("csrf_token", token).
			WithFormField("passphrase", "MyPassphrase").
			Expect().Status(303)

		res.Header("Location").Equal("https://home.cozy.example.net/")
		res.Cookies().Length().Equal(2)
		res.Cookie("__Host-_csrf").Value().Equal(token)
		res.Cookie(session.CookieName(testInstance)).Value().NotEmpty()

		var results []*session.LoginEntry
		err := couchdb.GetAllDocs(
			testInstance,
			consts.SessionsLogins,
			&couchdb.AllDocsRequest{Limit: 100},
			&results,
		)
		assert.NoError(t, err)
		assert.Equal(t, 1, len(results))
		assert.Equal(t, "Go-http-client/1.1", results[0].UA)
		assert.Equal(t, "127.0.0.1", results[0].IP)
		assert.False(t, results[0].CreatedAt.IsZero())
	})

	t.Run("LoginBlocked", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)
		token := getLoginCSRFToken(e)
		login := func() *httpexpect.Response {
			return e.POST("/auth/login").
				WithHost(domain).
				WithRedirectPolicy(httpexpect.DontFollowRedirects).
				WithHeader("Accept", "application/json").
				WithCookie("__Host-_csrf", token).
				WithFormField("csrf_token", token).
				WithFormField("passphrase", "MyPassphrase").
				Expect()
		}
		sess := login().Status(200).Cookie(session.CookieName(testInstance)).Value().NotEmpty().Raw()

		testInstance.BlockLogin("test")
		t.Cleanup(func() { config.GetConfig().CacheStorage.Clear("login-blocked:" + testInstance.Domain) })
		login().Status(401).JSON().Object().
			ValueEqual("error", testInstance.Translate(auth.LoginBlockedErrorKey))
		require.NotEqual(t, auth.LoginBlockedErrorKey, testInstance.Translate(auth.LoginBlockedErrorKey))

		// The session still works.
		e.GET("/test").
			WithHost(domain).
			WithCookie(session.CookieName(testInstance), sess).
			Expect().Status(200).
			Text(httpexpect.ContentOpts{MediaType: "text/plain"}).
			Equal("logged_in")
	})

	t.Run("LoginWithRedirect", func(t *testing.T) {
		t.Run("success", func(t *testing.T) {
			e := testutils.CreateTestClient(t, ts.URL)

			token := getLoginCSRFToken(e)
			e.POST("/auth/login").
				WithHost(domain).
				WithRedirectPolicy(httpexpect.DontFollowRedirects).
				WithCookie("__Host-_csrf", token).
				WithFormField("csrf_token", token).
				WithFormField("passphrase", "MyPassphrase").
				WithFormField("redirect", "https://sub."+domain+"/#myfragment").
				Expect().Status(303).
				Header("Location").Equal("https://sub.cozy.example.net/#myfragment")
		})

		t.Run("invalid redirect field", func(t *testing.T) {
			e := testutils.CreateTestClient(t, ts.URL)

			token := getLoginCSRFToken(e)
			e.POST("/auth/login").
				WithHost(domain).
				WithRedirectPolicy(httpexpect.DontFollowRedirects).
				WithCookie("__Host-_csrf", token).
				WithFormField("csrf_token", token).
				WithFormField("passphrase", "MyPassphrase").
				WithFormField("redirect", "foo.bar").
				Expect().Status(400)
		})
	})

	t.Run("DelegatedJWTLoginWithRedirect", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		token := jwt.NewWithClaims(jwt.SigningMethodHS256, session.ExternalClaims{
			RegisteredClaims: jwt.RegisteredClaims{
				Subject:   "sruti",
				IssuedAt:  jwt.NewNumericDate(time.Now()),
				ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
			},
			Name:  domain,
			Email: "sruti@external.notmycozy.net",
			Code:  "student",
		})
		signed, err := token.SignedString(JWTSecret)
		require.NoError(t, err)

		sessionID = e.GET("/auth/login").WithQuery("jwt", signed).
			WithHost(domain).
			WithRedirectPolicy(httpexpect.DontFollowRedirects).
			Expect().Status(303).
			Cookie(session.CookieName(testInstance)).Value().NotEmpty().Raw()
	})

	t.Run("IsLoggedInAfterLogin", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/test").
			WithHost(domain).
			WithCookie(session.CookieName(testInstance), sessionID).
			Expect().Status(200).
			Text(httpexpect.ContentOpts{MediaType: "text/plain"}).
			Equal("logged_in")
	})

	t.Run("HomeWhenLoggedIn", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/").
			WithHost(domain).
			WithRedirectPolicy(httpexpect.DontFollowRedirects).
			WithCookie(session.CookieName(testInstance), sessionID).
			Expect().Status(303).
			Header("Location").Equal("https://home.cozy.example.net/")
	})

	t.Run("RegisterClientNotJSON", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.POST("/auth/register").
			WithHost(domain).
			WithFormField("foo", "bar").
			Expect().Status(400)
	})

	t.Run("RegisterClientNoRedirectURI", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		obj := e.POST("/auth/register").
			WithHost(domain).
			WithHeader("Accept", "application/json").
			WithJSON(map[string]string{
				"client_name": "cozy-test",
				"software_id": "github.com/cozy/cozy-test",
			}).
			Expect().Status(400).
			JSON().Object()

		obj.ValueEqual("error", "invalid_redirect_uri")
		obj.ValueEqual("error_description", "redirect_uris is mandatory")
	})

	t.Run("RegisterClient with error", func(t *testing.T) {
		tests := []struct {
			name           string
			body           map[string]interface{}
			err            string
			errDescription string
		}{
			{
				name: "InvalidRedirectURI",
				body: map[string]interface{}{
					"redirect_uris": []string{"http://example.org/foo#bar"},
					"client_name":   "cozy-test",
					"software_id":   "github.com/cozy/cozy-test",
				},
				err:            "invalid_redirect_uri",
				errDescription: "http://example.org/foo#bar is invalid",
			},
			{
				name: "JavascriptRedirectURI",
				body: map[string]interface{}{
					"redirect_uris": []string{"JavaScript:alert(1)"},
					"client_name":   "cozy-test",
					"software_id":   "github.com/cozy/cozy-test",
				},
				err:            "invalid_redirect_uri",
				errDescription: "JavaScript:alert(1) is invalid",
			},
			{
				name: "DataRedirectURI",
				body: map[string]interface{}{
					"redirect_uris": []string{"data:text/html,hello"},
					"client_name":   "cozy-test",
					"software_id":   "github.com/cozy/cozy-test",
				},
				err:            "invalid_redirect_uri",
				errDescription: "data:text/html,hello is invalid",
			},
			{
				name: "VBScriptRedirectURI",
				body: map[string]interface{}{
					"redirect_uris": []string{"vbscript:msgbox(1)"},
					"client_name":   "cozy-test",
					"software_id":   "github.com/cozy/cozy-test",
				},
				err:            "invalid_redirect_uri",
				errDescription: "vbscript:msgbox(1) is invalid",
			},
			{
				name: "RelativeRedirectURI",
				body: map[string]interface{}{
					"redirect_uris": []string{"not a url"},
					"client_name":   "cozy-test",
					"software_id":   "github.com/cozy/cozy-test",
				},
				err:            "invalid_redirect_uri",
				errDescription: "not a url is invalid",
			},
			{
				name: "NoClientName",
				body: map[string]interface{}{
					"redirect_uris": []string{"https://example.org/oauth/callback"},
					"software_id":   "github.com/cozy/cozy-test",
				},
				err:            "invalid_client_metadata",
				errDescription: "client_name is mandatory",
			},
			{
				name: "NoSoftwareID",
				body: map[string]interface{}{
					"redirect_uris": []string{"https://example.org/oauth/callback"},
					"client_name":   "cozy-test",
				},
				err:            "invalid_client_metadata",
				errDescription: "software_id is mandatory",
			},
		}

		for _, test := range tests {
			t.Run(test.name, func(t *testing.T) {
				e := testutils.CreateTestClient(t, ts.URL)

				obj := e.POST("/auth/register").
					WithHost(domain).
					WithHeader("Accept", "application/json").
					WithJSON(test.body).
					Expect().Status(400).
					JSON().Object()

				obj.ValueEqual("error", test.err)
				obj.ValueEqual("error_description", test.errDescription)
			})
		}
	})

	t.Run("RegisterClientSuccessWithJustMandatoryFields", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		obj := e.POST("/auth/register").
			WithHost(domain).
			WithHeader("Accept", "application/json").
			WithJSON(map[string]interface{}{
				"redirect_uris": []string{"https://example.org/oauth/callback"},
				"client_name":   "cozy-test",
				"software_id":   "github.com/cozy/cozy-test",
			}).
			Expect().Status(201).
			JSON().Object()

		obj.ValueEqual("client_secret_expires_at", 0)
		obj.ValueEqual("redirect_uris", []string{"https://example.org/oauth/callback"})
		obj.ValueEqual("grant_types", []string{"authorization_code", "refresh_token"})
		obj.ValueEqual("response_types", []string{"code"})
		obj.ValueEqual("client_name", "cozy-test")
		obj.ValueEqual("software_id", "github.com/cozy/cozy-test")

		clientID = obj.Value("client_id").String().NotEmpty().NotEqual("ignored").Raw()
		clientSecret = obj.Value("client_secret").String().NotEmpty().NotEqual("ignored").Raw()
		registrationToken = obj.Value("registration_access_token").String().NotEmpty().NotEqual("ignored").Raw()
	})

	t.Run("RegisterClientSuccessWithAllFields", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		obj := e.POST("/auth/register").
			WithHost(domain).
			WithHeader("Accept", "application/json").
			WithJSON(map[string]interface{}{
				"_id":                       "ignored",
				"_rev":                      "ignored",
				"client_id":                 "ignored",
				"client_secret":             "ignored",
				"client_secret_expires_at":  42,
				"registration_access_token": "ignored",
				"redirect_uris":             []string{"https://example.org/oauth/callback"},
				"grant_types":               []string{"ignored"},
				"response_types":            []string{"ignored"},
				"client_name":               "new-cozy-test",
				"client_kind":               "test",
				"client_uri":                "https://github.com/cozy/cozy-test",
				"logo_uri":                  "https://raw.github.com/cozy/cozy-setup/gh-pages/assets/images/happycloud.png",
				"policy_uri":                "https://github/com/cozy/cozy-test/master/policy.md",
				"software_id":               "github.com/cozy/cozy-test",
				"software_version":          "v0.1.2",
			}).
			Expect().Status(201).
			JSON().Object()

		obj.NotContainsKey("_id")
		obj.NotContainsKey("_rev")
		obj.Value("registration_access_token").String().NotEmpty().NotEqual("ignored").Raw()

		obj.ValueEqual("client_secret_expires_at", 0)
		obj.ValueEqual("redirect_uris", []string{"https://example.org/oauth/callback"})
		obj.ValueEqual("grant_types", []string{"authorization_code", "refresh_token"})
		obj.ValueEqual("response_types", []string{"code"})
		obj.ValueEqual("client_name", "new-cozy-test")
		obj.ValueEqual("client_kind", "test")
		obj.ValueEqual("client_uri", "https://github.com/cozy/cozy-test")
		obj.ValueEqual("logo_uri", "https://raw.github.com/cozy/cozy-setup/gh-pages/assets/images/happycloud.png")
		obj.ValueEqual("policy_uri", "https://github/com/cozy/cozy-test/master/policy.md")
		obj.ValueEqual("software_id", "github.com/cozy/cozy-test")
		obj.ValueEqual("software_version", "v0.1.2")

		altClientID = obj.Value("client_id").String().NotEmpty().NotEqual("ignored").Raw()
		altRegistrationToken = obj.Value("registration_access_token").String().NotEmpty().NotEqual("ignored").Raw()
	})

	t.Run("RegisterSharingClientSuccess", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		obj := e.POST("/auth/register").
			WithHost(domain).
			WithHeader("Accept", "application/json").
			WithJSON(map[string]interface{}{
				"redirect_uris": []string{"https://cozy.example.org/sharings/answer"},
				"client_name":   "John",
				"software_id":   "github.com/cozy/cozy-stack",
				"client_kind":   "sharing",
				"client_uri":    "https://cozy.example.org",
			}).
			Expect().Status(201).
			JSON().Object()

		obj.Value("client_id").String().NotEmpty().NotEqual("ignored").Raw()
		obj.Value("client_secret").String().NotEmpty().NotEqual("ignored").Raw()
		obj.Value("registration_access_token").String().NotEmpty().NotEqual("ignored").Raw()

		obj.ValueEqual("client_secret_expires_at", 0)
		obj.ValueEqual("redirect_uris", []string{"https://cozy.example.org/sharings/answer"})
		obj.ValueEqual("client_name", "John")
		obj.ValueEqual("software_id", "github.com/cozy/cozy-stack")
	})

	t.Run("DeleteClientNoToken", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.DELETE("/auth/register/" + altClientID).
			WithHost(domain).
			Expect().Status(401)
	})

	t.Run("DeleteClientSuccess", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.DELETE("/auth/register/"+altClientID).
			WithHost(domain).
			WithHeader("Authorization", "Bearer "+altRegistrationToken).
			Expect().Status(204)

		// And next calls should return a 204 too
		e.DELETE("/auth/register/"+altClientID).
			WithHost(domain).
			WithHeader("Authorization", "Bearer "+altRegistrationToken).
			Expect().Status(204)
	})

	t.Run("ReadClientNoToken", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/auth/register/"+clientID).
			WithHost(domain).
			WithHeader("Accept", "application/json").
			Expect().Status(401).
			Body().NotContains(clientSecret)
	})

	t.Run("ReadClientInvalidToken", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/auth/register/"+clientID).
			WithHost(domain).
			WithHeader("Accept", "application/json").
			WithHeader("Authorization", "Bearer "+altRegistrationToken).
			Expect().Status(401).
			Body().NotContains(clientSecret)
	})

	t.Run("DeprecatedApp", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		deprecatedClientID := e.POST("/auth/register").
			WithHost(domain).
			WithHeader("Accept", "application/json").
			WithJSON(map[string]interface{}{
				"redirect_uris": []string{"https://example.org/oauth/callback"},
				"client_name":   "cozy-test",
				"software_id":   "github.com/some-deprecated-app",
			}).
			Expect().Status(201).
			JSON().Object().
			Value("client_id").String().NotEmpty().NotEqual("ignored").Raw()

		body := e.GET("/auth/authorize").
			WithHeader("User-Agent", "Mozilla/5.0 (Linux; U; Android 1.5; de-; HTC Magic Build/PLAT-RC33) AppleWebKit/528.5+ (KHTML, like Gecko) Version/3.1.2 Mobile Safari/525.20.1").
			WithQuery("response_type", "code").
			WithQuery("state", "123456").
			WithQuery("scope", "files:read").
			WithQuery("redirect_uri", "https://example.org/oauth/callback").
			WithQuery("client_id", deprecatedClientID).
			WithHost(domain).
			WithRedirectPolicy(httpexpect.DontFollowRedirects).
			Expect().Status(200).
			Body()

		body.Contains(`href="market://some-market-url"`)
	})

	t.Run("ReadClientInvalidClientID", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/auth/register/"+altClientID).
			WithHost(domain).
			WithHeader("Accept", "application/json").
			WithHeader("Authorization", "Bearer "+altRegistrationToken).
			Expect().Status(404)
	})

	t.Run("ReadClientSuccess", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		obj := e.GET("/auth/register/"+clientID).
			WithHost(domain).
			WithHeader("Accept", "application/json").
			WithHeader("Authorization", "Bearer "+registrationToken).
			Expect().Status(200).
			JSON().Object()

		obj.ValueEqual("client_id", clientID)
		obj.ValueEqual("client_secret", clientSecret)
		obj.ValueEqual("client_secret_expires_at", 0)
		obj.NotContainsKey("registration_access_token")
		obj.ValueEqual("redirect_uris", []string{"https://example.org/oauth/callback"})
		obj.ValueEqual("grant_types", []string{"authorization_code", "refresh_token"})
		obj.ValueEqual("response_types", []string{"code"})
		obj.ValueEqual("client_name", "cozy-test")
		obj.ValueEqual("software_id", "github.com/cozy/cozy-test")
	})

	t.Run("UpdateClientDeletedClientID", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.PUT("/auth/register/"+altClientID).
			WithHost(domain).
			WithHeader("Accept", "application/json").
			WithHeader("Authorization", "Bearer "+registrationToken).
			WithJSON(map[string]string{
				"client_id": altClientID,
			}).
			Expect().Status(404)
	})

	t.Run("UpdateClientInvalidClientID", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		obj := e.PUT("/auth/register/"+clientID).
			WithHost(domain).
			WithHeader("Accept", "application/json").
			WithHeader("Authorization", "Bearer "+registrationToken).
			WithJSON(map[string]string{
				"client_id": "123456789",
			}).
			Expect().Status(400).
			JSON().Object()

		obj.ValueEqual("error", "invalid_client_id")
		obj.ValueEqual("error_description", "client_id is mandatory")
	})

	t.Run("UpdateClientNoRedirectURI", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		obj := e.PUT("/auth/register/"+clientID).
			WithHost(domain).
			WithHeader("Accept", "application/json").
			WithHeader("Authorization", "Bearer "+registrationToken).
			WithJSON(map[string]string{
				"client_id":   clientID,
				"client_name": "cozy-test",
				"software_id": "github.com/cozy/cozy-test",
			}).
			Expect().Status(400).
			JSON().Object()

		obj.ValueEqual("error", "invalid_redirect_uri")
		obj.ValueEqual("error_description", "redirect_uris is mandatory")
	})

	t.Run("UpdateClientJavascriptRedirectURI", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		obj := e.PUT("/auth/register/"+clientID).
			WithHost(domain).
			WithHeader("Accept", "application/json").
			WithHeader("Authorization", "Bearer "+registrationToken).
			WithJSON(map[string]interface{}{
				"client_id":     clientID,
				"client_name":   "cozy-test",
				"redirect_uris": []string{"javascript:alert(1)"},
				"software_id":   "github.com/cozy/cozy-test",
			}).
			Expect().Status(400).
			JSON().Object()

		obj.ValueEqual("error", "invalid_redirect_uri")
	})

	t.Run("UpdateClientSuccess", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		obj := e.PUT("/auth/register/"+clientID).
			WithHost(domain).
			WithHeader("Accept", "application/json").
			WithHeader("Authorization", "Bearer "+registrationToken).
			WithJSON(map[string]interface{}{
				"client_id":        clientID,
				"client_name":      "cozy-test-new-name",
				"redirect_uris":    []string{"https://example.org/oauth/callback"},
				"software_id":      "github.com/cozy/cozy-test",
				"software_version": "v0.1.3",
			}).
			Expect().Status(200).
			JSON().Object()

		obj.ValueEqual("client_id", clientID)
		obj.ValueEqual("client_secret", clientSecret)
		obj.ValueEqual("client_secret_expires_at", 0)
		obj.NotContainsKey("registration_access_token")
		obj.ValueEqual("redirect_uris", []string{"https://example.org/oauth/callback"})
		obj.ValueEqual("grant_types", []string{"authorization_code", "refresh_token"})
		obj.ValueEqual("response_types", []string{"code"})
		obj.ValueEqual("client_name", "cozy-test-new-name")
		obj.ValueEqual("software_id", "github.com/cozy/cozy-test")
		obj.ValueEqual("software_version", "v0.1.3")
	})

	t.Run("UpdateClientSecret", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		obj := e.PUT("/auth/register/"+clientID).
			WithHost(domain).
			WithHeader("Accept", "application/json").
			WithHeader("Authorization", "Bearer "+registrationToken).
			WithJSON(map[string]interface{}{
				"client_id":        clientID,
				"client_secret":    clientSecret,
				"redirect_uris":    []string{"https://example.org/oauth/callback"},
				"client_name":      "cozy-test",
				"software_id":      "github.com/cozy/cozy-test",
				"software_version": "v0.1.4",
			}).
			Expect().Status(200).
			JSON().Object()

		clientSecret = obj.Value("client_secret").String().NotEqual(clientSecret).Raw()

		obj.ValueEqual("client_id", clientID)
		obj.ValueEqual("client_secret_expires_at", 0)
		obj.NotContainsKey("registration_access_token")
		obj.ValueEqual("redirect_uris", []string{"https://example.org/oauth/callback"})
		obj.ValueEqual("grant_types", []string{"authorization_code", "refresh_token"})
		obj.ValueEqual("response_types", []string{"code"})
		obj.ValueEqual("client_name", "cozy-test")
		obj.ValueEqual("software_id", "github.com/cozy/cozy-test")
		obj.ValueEqual("software_version", "v0.1.4")
	})

	t.Run("AuthorizeFormRedirectsWhenNotLoggedIn", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/auth/authorize").
			WithQuery("response_type", "code").
			WithQuery("state", "123456").
			WithQuery("scope", "files:read").
			WithQuery("redirect_uri", "https://example.org/oauth/callback").
			WithQuery("client_id", clientID).
			WithHost(domain).
			WithRedirectPolicy(httpexpect.DontFollowRedirects).
			Expect().Status(303)
	})

	t.Run("AuthorizeFormBadResponseType", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/auth/authorize").
			WithQuery("response_type", "token"). // invalid
			WithQuery("state", "123456").
			WithQuery("scope", "files:read").
			WithQuery("redirect_uri", "https://example.org/oauth/callback").
			WithQuery("client_id", clientID).
			WithHost(domain).
			Expect().Status(400).
			ContentType("text/html", "utf-8").
			Body().Contains("Invalid response type")
	})

	t.Run("AuthorizeFormNoState", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/auth/authorize").
			WithQuery("response_type", "code").
			WithQuery("scope", "files:read").
			WithQuery("redirect_uri", "https://example.org/oauth/callback").
			WithQuery("client_id", clientID).
			WithHost(domain).
			Expect().Status(400).
			ContentType("text/html", "utf-8").
			Body().Contains("The state parameter is mandatory")
	})

	t.Run("AuthorizeFormNoClientId", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/auth/authorize").
			WithQuery("response_type", "code").
			WithQuery("state", "123456").
			WithQuery("scope", "files:read").
			WithQuery("redirect_uri", "https://example.org/oauth/callback").
			WithHost(domain).
			Expect().Status(400).
			ContentType("text/html", "utf-8").
			Body().Contains("The client_id parameter is mandatory")
	})

	t.Run("AuthorizeFormNoRedirectURI", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/auth/authorize").
			WithQuery("response_type", "code").
			WithQuery("state", "123456").
			WithQuery("scope", "files:read").
			WithQuery("client_id", clientID).
			WithHost(domain).
			Expect().Status(400).
			ContentType("text/html", "utf-8").
			Body().Contains("The redirect_uri parameter is mandatory")
	})

	t.Run("AuthorizeFormNoScope", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/auth/authorize").
			WithQuery("response_type", "code").
			WithQuery("state", "123456").
			WithQuery("redirect_uri", "https://example.org/oauth/callback").
			WithQuery("client_id", clientID).
			WithHost(domain).
			Expect().Status(400).
			ContentType("text/html", "utf-8").
			Body().Contains("The scope parameter is mandatory")
	})

	t.Run("AuthorizeFormInvalidClient", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/auth/authorize").
			WithQuery("response_type", "code").
			WithQuery("state", "123456").
			WithQuery("redirect_uri", "https://example.org/oauth/callback").
			WithQuery("scope", "files:read").
			WithQuery("client_id", "foo").
			WithHost(domain).
			Expect().Status(400).
			ContentType("text/html", "utf-8").
			Body().Contains("The client must be registered")
	})

	t.Run("AuthorizeFormInvalidRedirectURI", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/auth/authorize").
			WithQuery("response_type", "code").
			WithQuery("state", "123456").
			WithQuery("redirect_uri", "https://evil.com/").
			WithQuery("scope", "files:read").
			WithQuery("client_id", clientID).
			WithHost(domain).
			Expect().Status(400).
			ContentType("text/html", "utf-8").
			Body().Contains("The redirect_uri parameter doesn&#39;t match the registered ones")
	})

	t.Run("AuthorizeFormSuccess", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		resBody := e.GET("/auth/authorize").
			WithQuery("response_type", "code").
			WithQuery("state", "123456").
			WithQuery("redirect_uri", "https://example.org/oauth/callback").
			WithQuery("scope", "files:read").
			WithQuery("client_id", clientID).
			WithCookie(session.CookieName(testInstance), sessionID).
			WithHost(domain).
			WithRedirectPolicy(httpexpect.DontFollowRedirects).
			Expect().Status(200).
			ContentType("text/html", "utf-8").
			Body()

		resBody.Contains("would like to access the following data from your workplace")
		matches := resBody.Match(`<input type="hidden" name="csrf_token" value="(\w+)"`)
		matches.Length().Equal(2)
		csrfToken = matches.Index(1).Raw()
	})

	t.Run("AuthorizeFormClientMobileApp", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		var oauthClient oauth.Client

		u := "https://example.org/oauth/callback"
		oauthClient.RedirectURIs = []string{u}
		oauthClient.ClientName = "cozy-test-2"
		oauthClient.SoftwareID = "registry://drive"
		oauthClient.Create(testInstance)

		e.GET("/auth/authorize").
			WithQuery("response_type", "code").
			WithQuery("state", "123456").
			WithQuery("redirect_uri", "https://example.org/oauth/callback").
			WithQuery("client_id", oauthClient.ClientID).
			WithCookie(session.CookieName(testInstance), sessionID).
			WithHost(domain).
			Expect().Status(200).
			ContentType("text/html", "utf-8").
			Body().
			Contains("io.cozy.files")
	})

	t.Run("AuthorizeFormFlagshipApp", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		var oauthClient oauth.Client

		u := "https://example.org/oauth/callback"
		oauthClient.RedirectURIs = []string{u}
		oauthClient.ClientName = "cozy-test-2"
		oauthClient.SoftwareID = "registry://drive"
		oauthClient.Create(testInstance)

		e.GET("/auth/authorize").
			WithQuery("response_type", "code").
			WithQuery("state", "123456").
			WithQuery("redirect_uri", "https://example.org/oauth/callback").
			WithQuery("client_id", clientID).
			WithQuery("scope", "*").
			WithQuery("code_challenge", "w6uP8Tcg6K2QR905Rms8iXTlksL6OD1KOWBxTK7wxPI").
			WithQuery("code_challenge_method", "S256").
			WithCookie(session.CookieName(testInstance), sessionID).
			WithHost(domain).
			Expect().Status(200).
			ContentType("text/html", "utf-8").
			Body().
			NotContains("would like to access the following data from your workplace").
			Contains("The origin of this application is not certified.")
	})

	var selfDeclaredClientID, selfDeclaredRegistrationToken string

	t.Run("RegisterClientIgnoresServerFlags", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		obj := e.POST("/auth/register").
			WithHost(domain).
			WithHeader("Accept", "application/json").
			WithJSON(map[string]interface{}{
				"redirect_uris":         []string{"https://example.org/oauth/callback"},
				"client_name":           "cozy-test-self-declared",
				"software_id":           "github.com/cozy/cozy-test",
				"flagship":              true,
				"certified_from_store":  true,
				"created_at_onboarding": true,
				"oidc_session_id":       "some-sid",
				"pending":               false,
			}).
			Expect().Status(201).
			JSON().Object()

		obj.NotContainsKey("flagship")
		obj.NotContainsKey("certified_from_store")
		obj.NotContainsKey("created_at_onboarding")
		obj.NotContainsKey("oidc_session_id")
		selfDeclaredClientID = obj.Value("client_id").String().NotEmpty().Raw()
		selfDeclaredRegistrationToken = obj.Value("registration_access_token").String().NotEmpty().Raw()

		stored, err := oauth.FindClient(testInstance, selfDeclaredClientID)
		require.NoError(t, err)
		assert.False(t, stored.Flagship)
		assert.False(t, stored.CertifiedFromStore)
		assert.False(t, stored.CreatedAtOnboarding)
		assert.Empty(t, stored.OIDCSessionID)
		assert.True(t, stored.Pending)
	})

	t.Run("AuthorizeFormSelfDeclaredFlagship", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/auth/authorize").
			WithRedirectPolicy(httpexpect.DontFollowRedirects).
			WithQuery("response_type", "code").
			WithQuery("state", "123456").
			WithQuery("redirect_uri", "https://example.org/oauth/callback").
			WithQuery("client_id", selfDeclaredClientID).
			WithQuery("scope", "*").
			WithQuery("code_challenge", "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM").
			WithQuery("code_challenge_method", "S256").
			WithCookie(session.CookieName(testInstance), sessionID).
			WithHost(domain).
			Expect().Status(200).
			ContentType("text/html", "utf-8").
			Body().
			Contains("The origin of this application is not certified.")
	})

	t.Run("UpdateClientIgnoresServerFlags", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.PUT("/auth/register/"+selfDeclaredClientID).
			WithHost(domain).
			WithHeader("Accept", "application/json").
			WithHeader("Authorization", "Bearer "+selfDeclaredRegistrationToken).
			WithJSON(map[string]interface{}{
				"client_id":             selfDeclaredClientID,
				"client_name":           "cozy-test-self-declared",
				"redirect_uris":         []string{"https://example.org/oauth/callback"},
				"software_id":           "github.com/cozy/cozy-test",
				"flagship":              true,
				"certified_from_store":  true,
				"created_at_onboarding": true,
				"oidc_session_id":       "some-sid",
				"pending":               false,
			}).
			Expect().Status(200)

		stored, err := oauth.FindClient(testInstance, selfDeclaredClientID)
		require.NoError(t, err)
		assert.False(t, stored.Flagship)
		assert.False(t, stored.CertifiedFromStore)
		assert.False(t, stored.CreatedAtOnboarding)
		assert.Empty(t, stored.OIDCSessionID)
		assert.True(t, stored.Pending)
	})

	t.Run("UpdateClientKeepsServerFlags", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		attested := oauth.Client{
			RedirectURIs: []string{"https://example.org/oauth/callback"},
			ClientName:   "cozy-test-attested",
			SoftwareID:   "github.com/cozy/cozy-test",
		}
		require.Nil(t, attested.Create(testInstance))
		stored, err := oauth.FindClient(testInstance, attested.ClientID)
		require.NoError(t, err)
		stored.CertifiedFromStore = true
		stored.CreatedAtOnboarding = true
		stored.OIDCSessionID = "attested-sid"
		stored.Pending = false
		require.NoError(t, stored.SetFlagship(testInstance))

		e.PUT("/auth/register/"+attested.ClientID).
			WithHost(domain).
			WithHeader("Accept", "application/json").
			WithHeader("Authorization", "Bearer "+attested.RegistrationToken).
			WithJSON(map[string]interface{}{
				"client_id":     attested.ClientID,
				"client_name":   "cozy-test-attested-renamed",
				"redirect_uris": []string{"https://example.org/oauth/callback"},
				"software_id":   "github.com/cozy/cozy-test",
			}).
			Expect().Status(200)

		updated, err := oauth.FindClient(testInstance, attested.ClientID)
		require.NoError(t, err)
		assert.Equal(t, "cozy-test-attested-renamed", updated.ClientName)
		assert.True(t, updated.Flagship)
		assert.True(t, updated.CertifiedFromStore)
		assert.True(t, updated.CreatedAtOnboarding)
		assert.Equal(t, "attested-sid", updated.OIDCSessionID)
		assert.False(t, updated.Pending)
	})

	t.Run("UpdateClientKeepsSoftwareID", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		client := oauth.Client{
			RedirectURIs: []string{"https://example.org/oauth/callback"},
			ClientName:   "cozy-test-software-id",
			SoftwareID:   "github.com/cozy/cozy-test",
		}
		require.Nil(t, client.Create(testInstance))

		e.PUT("/auth/register/"+client.ClientID).
			WithHost(domain).
			WithHeader("Accept", "application/json").
			WithHeader("Authorization", "Bearer "+client.RegistrationToken).
			WithJSON(map[string]interface{}{
				"client_id":     client.ClientID,
				"client_name":   "cozy-test-software-id",
				"redirect_uris": []string{"https://example.org/oauth/callback"},
				"software_id":   "registry://drive",
			}).
			Expect().Status(200)

		updated, err := oauth.FindClient(testInstance, client.ClientID)
		require.NoError(t, err)
		assert.Equal(t, "github.com/cozy/cozy-test", updated.SoftwareID)
	})

	t.Run("AuthorizeWhenNotLoggedIn", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.POST("/auth/authorize").
			WithFormField("state", "123456").
			WithFormField("client_id", clientID).
			WithFormField("redirect_uri", "https://example.org/oauth/callback").
			WithFormField("scope", "files:read").
			WithFormField("csrf_token", csrfToken).
			WithFormField("response_type", "code").
			WithHost(domain).
			Expect().Status(403)
	})

	t.Run("AuthorizeWithInvalidCSRFToken", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.POST("/auth/authorize").
			WithFormField("state", "123456").
			WithFormField("client_id", clientID).
			WithFormField("redirect_uri", "https://example.org/oauth/callback").
			WithFormField("scope", "files:read").
			WithFormField("csrf_token", "azertyuiop").
			WithFormField("response_type", "code").
			WithHost(domain).
			WithCookie("__Host-_csrf", csrfToken).
			Expect().Status(403).
			Text(httpexpect.ContentOpts{MediaType: "text/plain"}).
			Contains("invalid csrf token")
	})

	t.Run("AuthorizeMoveOnlyForTheMoveService", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)
		previous := conf.Move.URL
		conf.Move.URL = "https://move.example.net/"
		t.Cleanup(func() {
			conf.Move.URL = previous
			// The next tests count the access codes.
			require.NoError(t, couchdb.ResetDB(testInstance, consts.OAuthAccessCodes))
		})

		postMove := func(redirect string) *httpexpect.Response {
			return e.POST("/auth/authorize/move").
				WithFormField("passphrase", "MyPassphrase").
				WithFormField("csrf_token", csrfToken).
				WithCookie("__Host-_csrf", csrfToken).
				WithFormField("client_id", clientID).
				WithFormField("state", "123456").
				WithFormField("redirect", redirect).
				WithHost(domain).
				Expect()
		}

		// Any registered client can ask for this page, with its own redirect.
		e.GET("/auth/authorize/move").
			WithQuery("state", "123456").
			WithQuery("client_id", clientID).
			WithQuery("redirect_uri", "https://example.org/oauth/callback").
			WithHost(domain).
			Expect().Status(400)

		require.NoError(t, couchdb.ResetDB(testInstance, consts.OAuthAccessCodes))
		for _, redirect := range []string{
			"https://example.org/oauth/callback",
			"http://move.example.net/callback/target",
			"https://move.example.net.evil.example/callback/target",
		} {
			postMove(redirect).Status(400)
		}
		var codes []oauth.AccessCode
		require.NoError(t, couchdb.GetAllDocs(testInstance, consts.OAuthAccessCodes, &couchdb.AllDocsRequest{}, &codes))
		require.Empty(t, codes)

		postMove("https://move.example.net/callback/target").Status(200).
			JSON().Object().Value("redirect").String().
			HasPrefix("https://move.example.net/callback/target?").Contains("code=")

		// Without a move service, a relative redirect must not match it.
		conf.Move.URL = ""
		postMove("/callback/target").Status(400)
	})

	t.Run("AuthorizeWithNoState", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.POST("/auth/authorize").
			WithFormField("client_id", clientID).
			WithFormField("redirect_uri", "https://example.org/oauth/callback").
			WithFormField("scope", "files:read").
			WithFormField("csrf_token", csrfToken).
			WithFormField("response_type", "code").
			WithHost(domain).
			WithCookie("__Host-_csrf", csrfToken).
			Expect().Status(400).
			ContentType("text/html", "utf-8").
			Body().Contains("The state parameter is mandatory")
	})

	t.Run("AuthorizeWithNoClientID", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.POST("/auth/authorize").
			WithFormField("state", "123456").
			WithFormField("redirect_uri", "https://example.org/oauth/callback").
			WithFormField("scope", "files:read").
			WithFormField("csrf_token", csrfToken).
			WithFormField("response_type", "code").
			WithHost(domain).
			WithCookie("__Host-_csrf", csrfToken).
			Expect().Status(400).
			ContentType("text/html", "utf-8").
			Body().Contains("The client_id parameter is mandatory")
	})

	t.Run("AuthorizeWithInvalidClientID", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.POST("/auth/authorize").
			WithFormField("state", "123456").
			WithFormField("client_id", "invalid").
			WithFormField("redirect_uri", "https://example.org/oauth/callback").
			WithFormField("scope", "files:read").
			WithFormField("csrf_token", csrfToken).
			WithFormField("response_type", "code").
			WithHost(domain).
			WithCookie("__Host-_csrf", csrfToken).
			Expect().Status(400).
			ContentType("text/html", "utf-8").
			Body().Contains("The client must be registered")
	})

	t.Run("AuthorizeWithNoRedirectURI", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.POST("/auth/authorize").
			WithFormField("state", "123456").
			WithFormField("client_id", clientID).
			WithFormField("scope", "files:read").
			WithFormField("csrf_token", csrfToken).
			WithFormField("response_type", "code").
			WithHost(domain).
			WithCookie("__Host-_csrf", csrfToken).
			Expect().Status(400).
			ContentType("text/html", "utf-8").
			Body().Contains("The redirect_uri parameter is mandatory")
	})

	t.Run("AuthorizeWithInvalidURI", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.POST("/auth/authorize").
			WithFormField("state", "123456").
			WithFormField("client_id", clientID).
			WithFormField("scope", "files:read").
			WithFormField("redirect_uri", "/oauth/callback").
			WithFormField("csrf_token", csrfToken).
			WithFormField("response_type", "code").
			WithHost(domain).
			WithCookie("__Host-_csrf", csrfToken).
			Expect().Status(400).
			ContentType("text/html", "utf-8").
			Body().Contains("The redirect_uri parameter doesn&#39;t match the registered ones")
	})

	t.Run("AuthorizeWithNoScope", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.POST("/auth/authorize").
			WithFormField("state", "123456").
			WithFormField("client_id", clientID).
			WithFormField("redirect_uri", "https://example.org/oauth/callback").
			WithFormField("csrf_token", csrfToken).
			WithFormField("response_type", "code").
			WithHost(domain).
			WithCookie("__Host-_csrf", csrfToken).
			Expect().Status(400).
			ContentType("text/html", "utf-8").
			Body().Contains("The scope parameter is mandatory")
	})

	t.Run("AuthorizeSuccess", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		redirectURL := e.POST("/auth/authorize").
			WithFormField("state", "123456").
			WithFormField("client_id", clientID).
			WithFormField("scope", "files:read").
			WithFormField("redirect_uri", "https://example.org/oauth/callback").
			WithFormField("csrf_token", csrfToken).
			WithFormField("response_type", "code").
			WithHost(domain).
			WithCookie("__Host-_csrf", csrfToken).
			WithCookie(session.CookieName(testInstance), sessionID).
			WithRedirectPolicy(httpexpect.DontFollowRedirects).
			Expect().Status(302).
			Header("Location")

		var results []oauth.AccessCode
		req := &couchdb.AllDocsRequest{}
		err := couchdb.GetAllDocs(testInstance, consts.OAuthAccessCodes, req, &results)
		require.NoError(t, err)
		require.Len(t, results, 1)

		code = results[0].Code
		redirectURL.Equal(fmt.Sprintf("https://example.org/oauth/callback?access_code=%s&code=%s&state=123456#", code, code))
		assert.Equal(t, results[0].ClientID, clientID)
		assert.Equal(t, results[0].Scope, "files:read")
	})

	t.Run("AccessTokenNoGrantType", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.POST("/auth/access_token").
			WithFormField("client_id", clientID).
			WithFormField("client_secret", clientSecret).
			WithFormField("code", code).
			WithHost(domain).
			Expect().Status(400).
			JSON().Object().
			ValueEqual("error", "the grant_type parameter is mandatory")
	})

	t.Run("AccessTokenInvalidGrantType", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.POST("/auth/access_token").
			WithFormField("grant_type", "token"). // invalide
			WithFormField("client_id", clientID).
			WithFormField("client_secret", clientSecret).
			WithFormField("code", code).
			WithHost(domain).
			Expect().Status(400).
			JSON().Object().
			ValueEqual("error", "invalid grant type")
	})

	t.Run("AccessTokenNoClientID", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.POST("/auth/access_token").
			WithFormField("grant_type", "authorization_code").
			WithFormField("client_secret", clientSecret).
			WithFormField("code", code).
			WithHost(domain).
			Expect().Status(400).
			JSON().Object().
			ValueEqual("error", "the client_id parameter is mandatory")
	})

	t.Run("AccessTokenInvalidClientID", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.POST("/auth/access_token").
			WithFormField("grant_type", "authorization_code").
			WithFormField("client_id", "foo"). // invalid
			WithFormField("client_secret", clientSecret).
			WithFormField("code", code).
			WithHost(domain).
			Expect().Status(400).
			JSON().Object().
			ValueEqual("error", "the client must be registered")
	})

	t.Run("AccessTokenNoClientSecret", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.POST("/auth/access_token").
			WithFormField("grant_type", "authorization_code").
			WithFormField("client_id", clientID).
			WithFormField("code", code).
			WithHost(domain).
			Expect().Status(400).
			JSON().Object().
			ValueEqual("error", "the client_secret parameter is mandatory")
	})

	t.Run("AccessTokenInvalidClientSecret", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.POST("/auth/access_token").
			WithFormField("grant_type", "authorization_code").
			WithFormField("client_id", clientID).
			WithFormField("client_secret", "foo"). // invalid
			WithFormField("code", code).
			WithHost(domain).
			Expect().Status(400).
			JSON().Object().
			ValueEqual("error", "invalid client_secret")
	})

	t.Run("AccessTokenNoCode", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.POST("/auth/access_token").
			WithFormField("grant_type", "authorization_code").
			WithFormField("client_id", clientID).
			WithFormField("client_secret", clientSecret).
			WithHost(domain).
			Expect().Status(400).
			JSON().Object().
			ValueEqual("error", "the code parameter is mandatory")
	})

	t.Run("AccessTokenInvalidCode", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.POST("/auth/access_token").
			WithFormField("grant_type", "authorization_code").
			WithFormField("client_id", clientID).
			WithFormField("client_secret", clientSecret).
			WithFormField("code", "foo").
			WithHost(domain).
			Expect().Status(400).
			JSON().Object().
			ValueEqual("error", "invalid code")
	})

	t.Run("AccessTokenRejectsUnboundOrExpiredCode", func(t *testing.T) {
		other := oauth.Client{
			RedirectURIs: []string{"https://example.org/oauth/callback"},
			ClientName:   "cozy-test-other",
			SoftwareID:   "github.com/cozy/cozy-test",
		}
		require.Nil(t, other.Create(testInstance))

		cases := map[string]*oauth.AccessCode{
			"code of another client": {ClientID: clientID, IssuedAt: time.Now().Unix(), Scope: "files:read"},
			"expired code":           {ClientID: other.ClientID, IssuedAt: time.Now().Add(-oauth.AccessCodeTTL - time.Minute).Unix(), Scope: "files:read"},
		}
		for name, accessCode := range cases {
			t.Run(name, func(t *testing.T) {
				e := testutils.CreateTestClient(t, ts.URL)
				require.NoError(t, couchdb.CreateDoc(testInstance, accessCode))

				e.POST("/auth/access_token").
					WithFormField("grant_type", "authorization_code").
					WithFormField("client_id", other.ClientID).
					WithFormField("client_secret", other.ClientSecret).
					WithFormField("code", accessCode.Code).
					WithHost(domain).
					Expect().Status(400).
					JSON().Object().
					ValueEqual("error", "invalid code")

				var doc oauth.AccessCode
				err := couchdb.GetDoc(testInstance, consts.OAuthAccessCodes, accessCode.Code, &doc)
				assert.True(t, couchdb.IsNotFoundError(err), "the code is revoked, got %v", err)
			})
		}
	})

	t.Run("AccessTokenSuccess", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		obj := e.POST("/auth/access_token").
			WithFormField("grant_type", "authorization_code").
			WithFormField("client_id", clientID).
			WithFormField("client_secret", clientSecret).
			WithFormField("code", code).
			WithHost(domain).
			Expect().Status(200).
			JSON().Object()

		obj.ValueEqual("token_type", "bearer")
		obj.ValueEqual("scope", "files:read")

		assertValidToken(t, testInstance, obj.Value("access_token").String().Raw(), "access", clientID, "files:read")
		assertValidToken(t, testInstance, obj.Value("refresh_token").String().Raw(), "refresh", clientID, "files:read")

		refreshToken = obj.Value("refresh_token").String().NotEmpty().Raw()
	})

	t.Run("RefreshTokenNoToken", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.POST("/auth/access_token").
			WithFormField("grant_type", "refresh_token").
			WithFormField("client_id", clientID).
			WithFormField("client_secret", clientSecret).
			WithHost(domain).
			Expect().Status(400).
			JSON().Object().
			ValueEqual("error", "invalid refresh token")
	})

	t.Run("RefreshTokenInvalidToken", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.POST("/auth/access_token").
			WithFormField("grant_type", "refresh_token").
			WithFormField("client_id", clientID).
			WithFormField("client_secret", clientSecret).
			WithFormField("refresh_token", "foo").
			WithHost(domain).
			Expect().Status(400).
			JSON().Object().
			ValueEqual("error", "invalid refresh token")
	})

	t.Run("RefreshTokenInvalidSigningMethod", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		claims := permission.Claims{
			RegisteredClaims: jwt.RegisteredClaims{
				Audience: jwt.ClaimStrings{consts.RefreshTokenAudience},
				Issuer:   domain,
				IssuedAt: jwt.NewNumericDate(time.Now()),
				Subject:  clientID,
			},
			Scope: "files:write",
		}
		token := jwt.NewWithClaims(jwt.GetSigningMethod("none"), claims)
		fakeToken, err := token.SignedString(jwt.UnsafeAllowNoneSignatureType)
		require.NoError(t, err)

		e.POST("/auth/access_token").
			WithFormField("grant_type", "refresh_token").
			WithFormField("client_id", clientID).
			WithFormField("client_secret", clientSecret).
			WithFormField("refresh_token", fakeToken).
			WithHost(domain).
			Expect().Status(400).
			JSON().Object().
			ValueEqual("error", "invalid refresh token")
	})

	t.Run("RefreshTokenSuccess", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		obj := e.POST("/auth/access_token").
			WithFormField("grant_type", "refresh_token").
			WithFormField("client_id", clientID).
			WithFormField("client_secret", clientSecret).
			WithFormField("refresh_token", refreshToken).
			WithHost(domain).
			Expect().Status(200).
			JSON().Object()

		obj.ValueEqual("token_type", "bearer")
		obj.ValueEqual("scope", "files:read")
		obj.NotContainsKey("refresh_token")

		assertValidToken(t, testInstance, obj.Value("access_token").String().Raw(), "access", clientID, "files:read")
	})

	t.Run("RefreshTokenWithOldDomainIssuer", func(t *testing.T) {
		// This test simulates the scenario where an instance has been migrated
		// from an old domain to a new domain. The refresh token was issued with
		// the old domain as issuer, but the instance now has OldDomain set.
		// After refresh, a new refresh token should be issued with the current domain.

		e := testutils.CreateTestClient(t, ts.URL)

		// Set OldDomain on the instance to simulate migration
		oldDomain := "old." + domain
		testInstance.OldDomain = oldDomain
		require.NoError(t, instance.Update(testInstance))

		// Reload the instance to get the updated version
		var err error
		testInstance, err = lifecycle.GetInstance(testInstance.Domain)
		require.NoError(t, err)

		// Create a refresh token with the OLD domain as issuer
		// (simulating a token created before migration)
		oldDomainToken, err := crypto.NewJWT(testInstance.OAuthSecret, permission.Claims{
			RegisteredClaims: jwt.RegisteredClaims{
				Audience: jwt.ClaimStrings{consts.RefreshTokenAudience},
				Issuer:   oldDomain, // OLD domain as issuer
				IssuedAt: jwt.NewNumericDate(time.Now()),
				Subject:  clientID,
			},
			Scope: "files:read",
		})
		require.NoError(t, err)

		// Refresh should succeed and return a NEW refresh token with current domain
		obj := e.POST("/auth/access_token").
			WithFormField("grant_type", "refresh_token").
			WithFormField("client_id", clientID).
			WithFormField("client_secret", clientSecret).
			WithFormField("refresh_token", oldDomainToken).
			WithHost(domain).
			Expect().Status(200).
			JSON().Object()

		obj.HasValue("token_type", "bearer")
		obj.HasValue("scope", "files:read")

		// Verify the access token is valid
		assertValidToken(t, testInstance, obj.Value("access_token").String().Raw(), "access", clientID, "files:read")

		// A new refresh token should be returned with the current domain as issuer
		newRefreshToken := obj.Value("refresh_token").String().NotEmpty().Raw()
		assertValidToken(t, testInstance, newRefreshToken, "refresh", clientID, "files:read")

		// Verify the new refresh token has the current domain as issuer
		var newClaims permission.Claims
		err = crypto.ParseJWT(newRefreshToken, func(token *jwt.Token) (interface{}, error) {
			return testInstance.OAuthSecret, nil
		}, &newClaims)
		require.NoError(t, err)
		assert.Equal(t, domain, newClaims.Issuer, "New refresh token should have current domain as issuer")
	})

	t.Run("OAuthWithPKCE", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		/* Values taken from https://datatracker.ietf.org/doc/html/rfc7636#appendix-B */
		challenge := "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
		verifier := "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"

		/* 1. GET /auth/authorize */
		resBody := e.GET("/auth/authorize").
			WithQuery("response_type", "code").
			WithQuery("state", "123456").
			WithQuery("redirect_uri", "https://example.org/oauth/callback").
			WithQuery("scope", "files:read").
			WithQuery("client_id", clientID).
			WithQuery("code_challenge", challenge).
			WithQuery("code_challenge_method", "S256").
			WithCookie(session.CookieName(testInstance), sessionID).
			WithHost(domain).
			WithRedirectPolicy(httpexpect.DontFollowRedirects).
			Expect().Status(200).
			ContentType("text/html", "utf-8").
			Body()

		matches := resBody.Match(`<input type="hidden" name="csrf_token" value="(\w+)"`)
		matches.Length().Equal(2)
		csrfToken = matches.Index(1).Raw()

		/* 2. POST /auth/authorize */
		e.POST("/auth/authorize").
			WithFormField("state", "123456").
			WithFormField("client_id", clientID).
			WithFormField("scope", "files:read").
			WithFormField("redirect_uri", "https://example.org/oauth/callback").
			WithFormField("csrf_token", csrfToken).
			WithFormField("response_type", "code").
			WithFormField("code_challenge", challenge).
			WithFormField("code_challenge_method", "S256").
			WithHost(domain).
			WithCookie("__Host-_csrf", csrfToken).
			WithCookie(session.CookieName(testInstance), sessionID).
			WithRedirectPolicy(httpexpect.DontFollowRedirects).
			Expect().Status(302)

		var results []oauth.AccessCode
		allReq := &couchdb.AllDocsRequest{}
		err := couchdb.GetAllDocs(testInstance, consts.OAuthAccessCodes, allReq, &results)
		assert.NoError(t, err)
		var code string
		for _, result := range results {
			if result.Challenge != "" {
				code = result.Code
			}
		}
		require.NotEmpty(t, code)

		/* 3. POST /auth/access_token without code_verifier must fail */
		e.POST("/auth/access_token").
			WithFormField("grant_type", "authorization_code").
			WithFormField("client_id", clientID).
			WithFormField("client_secret", clientSecret).
			WithFormField("code", code).
			WithHost(domain).
			Expect().Status(400).
			JSON().Object().
			ValueEqual("error", "invalid code_verifier")

		/* 4. POST /auth/access_token with code_verifier should succeed */
		obj := e.POST("/auth/access_token").
			WithFormField("grant_type", "authorization_code").
			WithFormField("client_id", clientID).
			WithFormField("client_secret", clientSecret).
			WithFormField("code", code).
			WithFormField("code_verifier", verifier).
			WithHost(domain).
			Expect().Status(200).
			JSON().Object()

		obj.ValueEqual("token_type", "bearer")
		obj.ValueEqual("scope", "files:read")

		assertValidToken(t, testInstance, obj.Value("access_token").String().Raw(), "access", clientID, "files:read")
		assertValidToken(t, testInstance, obj.Value("refresh_token").String().Raw(), "refresh", clientID, "files:read")
	})

	t.Run("ConfirmFlagship", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		token, code, err := oauth.GenerateConfirmCode(testInstance, clientID)
		require.NoError(t, err)

		e.POST("/auth/clients/"+clientID+"/flagship").
			WithFormField("code", code).
			WithFormField("token", string(token)).
			WithHost(domain).
			Expect().Status(204)

		client, err := oauth.FindClient(testInstance, clientID)
		require.NoError(t, err)
		assert.True(t, client.Flagship)
	})

	t.Run("LoginFlagship", func(t *testing.T) {
		oauthClient := &oauth.Client{
			RedirectURIs:    []string{"cozy://flagship"},
			ClientName:      "Cozy Flagship",
			ClientKind:      "mobile",
			SoftwareID:      "cozy-flagship",
			SoftwareVersion: "0.1.0",
		}

		require.Nil(t, oauthClient.Create(testInstance))
		client, err := oauth.FindClient(testInstance, oauthClient.ClientID)
		require.NoError(t, err)
		client.CertifiedFromStore = true
		require.NoError(t, client.SetFlagship(testInstance))

		t.Run("WithAnInvalidPassPhrase", func(t *testing.T) {
			e := testutils.CreateTestClient(t, ts.URL)

			e.POST("/auth/login/flagship").
				WithHeader("Accept", "application/json").
				WithJSON(map[string]string{
					"passphrase":    "InvalidPassphrase",
					"client_id":     client.CouchID,
					"client_secret": client.ClientSecret,
				}).
				WithHost(domain).
				Expect().Status(401)
		})

		t.Run("WithAnInvalidClientSecret", func(t *testing.T) {
			e := testutils.CreateTestClient(t, ts.URL)

			e.POST("/auth/login/flagship").
				WithHeader("Accept", "application/json").
				WithJSON(map[string]string{
					"passphrase":    "MyPassphrase",
					"client_id":     client.CouchID,
					"client_secret": "InvalidClientSecret",
				}).
				WithHost(domain).
				Expect().Status(400)
		})

		t.Run("Success", func(t *testing.T) {
			e := testutils.CreateTestClient(t, ts.URL)

			obj := e.POST("/auth/login/flagship").
				WithHeader("Accept", "application/json").
				WithJSON(map[string]string{
					"passphrase":    "MyPassphrase",
					"client_id":     client.CouchID,
					"client_secret": client.ClientSecret,
				}).
				WithHost(domain).
				Expect().Status(200).
				JSON().Object()

			obj.Value("access_token").String().NotEmpty()
			obj.Value("refresh_token").String().NotEmpty()
			obj.ValueEqual("scope", "*")
			obj.ValueEqual("token_type", "bearer")
		})
	})

	t.Run("LogoutNoToken", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.DELETE("/auth/login").
			WithHost(domain).
			Expect().Status(401)
	})

	t.Run("LogoutSuccess", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		token := testInstance.BuildAppToken("home", "")

		_, err := permission.CreateWebappSet(testInstance, "home", permission.Set{}, "1.0.0")
		assert.NoError(t, err)

		e.DELETE("/auth/login").
			WithHeader("Authorization", "Bearer "+token).
			WithHost(domain).
			Expect().Status(204)

		err = permission.DestroyWebapp(testInstance, "home")
		require.NoError(t, err)
	})

	t.Run("LogoutOthers", func(t *testing.T) {
		// First two connexion
		e1 := testutils.CreateTestClient(t, ts.URL)
		e2 := testutils.CreateTestClient(t, ts.URL)

		// Third connexion closing e2 using the cookies from e1
		e3 := testutils.CreateTestClient(t, ts.URL)

		// Authenticate user 1
		csrfToken := getLoginCSRFToken(e1)
		res := e1.POST("/auth/login").
			WithFormField("passphrase", "MyPassphrase").
			WithFormField("csrf_token", csrfToken).
			WithCookie("__Host-_csrf", csrfToken).
			WithHost(domain).
			WithRedirectPolicy(httpexpect.DontFollowRedirects).
			Expect().Status(303)

		res.Cookie("__Host-_csrf").Value().NotEmpty()

		// Retrieve the session id from cozysessid
		rawSessID1 := res.Cookie("cozysessid").Value().NotEmpty().Raw()
		b, err := base64.RawURLEncoding.DecodeString(rawSessID1)
		require.NoError(t, err)
		sessionID1 := string(b[8 : 8+32])

		// Authenticate user 2
		csrfToken = getLoginCSRFToken(e2)
		res = e2.POST("/auth/login").
			WithFormField("passphrase", "MyPassphrase").
			WithFormField("csrf_token", csrfToken).
			WithCookie("__Host-_csrf", csrfToken).
			WithHost(domain).
			WithRedirectPolicy(httpexpect.DontFollowRedirects).
			Expect().Status(303)

		res.Cookie("__Host-_csrf").Value().NotEmpty()
		res.Cookie("cozysessid").Value().NotEmpty()

		token := testInstance.BuildAppToken("home", sessionID1)
		_, err = permission.CreateWebappSet(testInstance, "home", permission.Set{}, "1.0.0")
		assert.NoError(t, err)

		// Delete all the other sessions
		e3.DELETE("/auth/login/others").
			WithHost(domain).
			WithHeader("Authorization", "Bearer "+token).
			WithCookie("cozysessid", rawSessID1).
			Expect().Status(204)

		// Delete all the other sessions again give the same output
		e3.DELETE("/auth/login/others").
			WithHost(domain).
			WithHeader("Authorization", "Bearer "+token).
			WithCookie("cozysessid", rawSessID1).
			Expect().Status(204)

		err = permission.DestroyWebapp(testInstance, "home")
		assert.NoError(t, err)
	})

	t.Run("PassphraseResetLoggedIn", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		body := e.GET("/auth/passphrase_reset").
			WithHost(domain).
			Expect().Status(200).
			ContentType("text/html", "utf-8").
			Body()

		body.Contains("my password")
		body.Contains(`<input type="hidden" name="csrf_token"`)
	})

	t.Run("PassphraseReset", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		csrfToken := e.GET("/auth/passphrase_reset").
			WithHost(domain).
			Expect().Status(200).
			Cookie("__Host-_csrf").Value().Raw()

		e.POST("/auth/passphrase_reset").
			WithFormField("csrf_token", csrfToken).
			WithCookie("__Host-_csrf", csrfToken).
			WithHost(domain).
			Expect().Status(200).
			ContentType("text/html", "utf-8")
	})

	t.Run("PassphraseRenewFormNoToken", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/auth/passphrase_renew").
			WithHost(domain).
			Expect().Status(400).
			ContentType("text/html", "utf-8").
			Body().Contains(`The link to reset the password is truncated or has expired`)
	})

	t.Run("PassphraseRenewFormBadToken", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/auth/passphrase_renew").
			WithQuery("token", "invalid"). // invalid
			WithHost(domain).
			Expect().Status(400).
			ContentType("text/html", "utf-8").
			Body().Contains(`The link to reset the password is truncated or has expired`)
	})

	t.Run("PassphraseRenewFormWithToken", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/auth/passphrase_renew").
			WithQuery("token", "badbee"). // good format but invalid
			WithHost(domain).
			Expect().Status(400).
			JSON().Object().
			ValueEqual("error", "invalid_token")
	})

	t.Run("PassphraseRenew", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		d := "test.cozycloud.cc.web_reset_form"
		_ = lifecycle.Destroy(d)
		in1, err := lifecycle.Create(&lifecycle.Options{
			Domain: d,
			Locale: "en",
			Email:  "alice@example.com",
		})
		require.NoError(t, err)
		t.Cleanup(func() { _ = lifecycle.Destroy(d) })

		err = lifecycle.RegisterPassphrase(in1, in1.RegisterToken, lifecycle.PassParameters{
			Pass:       []byte("MyPass"),
			Iterations: 5000,
			Key:        "0.uRcMe+Mc2nmOet4yWx9BwA==|PGQhpYUlTUq/vBEDj1KOHVMlTIH1eecMl0j80+Zu0VRVfFa7X/MWKdVM6OM/NfSZicFEwaLWqpyBlOrBXhR+trkX/dPRnfwJD2B93hnLNGQ=",
		})
		require.NoError(t, err)

		csrfToken := e.GET("/auth/passphrase_reset").
			WithHost(d).
			Expect().Status(200).
			Cookie("__Host-_csrf").Value().Raw()

		e.POST("/auth/passphrase_reset").
			WithFormField("csrf_token", csrfToken).
			WithCookie("__Host-_csrf", csrfToken).
			WithHost(d).
			Expect().Status(200)

		in2, err := instance.Get(d)
		require.NoError(t, err)

		e.POST("/auth/passphrase_renew").
			WithFormField("passphrase_reset_token", hex.EncodeToString(in2.PassphraseResetToken)).
			WithFormField("passphrase", "NewPassphrase").
			WithFormField("csrf_token", csrfToken).
			WithCookie("__Host-_csrf", csrfToken).
			WithHost(d).
			WithRedirectPolicy(httpexpect.DontFollowRedirects).
			Expect().Status(303).
			Header("Location").
			Equal("https://test.cozycloud.cc.web_reset_form/auth/login")
	})

	t.Run("IsLoggedOutAfterLogout", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/test").
			WithHost(domain).
			Expect().Status(200).
			Text(httpexpect.ContentOpts{MediaType: "text/plain"}).
			Equal("who_are_you")
	})

	t.Run("PassphraseOnboarding", func(t *testing.T) {
		// e := testutils.CreateTestClient(t, ts.URL)
		e := httpexpect.WithConfig(httpexpect.Config{
			TestName: t.Name(),
			BaseURL:  ts.URL,
			Reporter: httpexpect.NewAssertReporter(t),
			Printers: []httpexpect.Printer{
				httpexpect.NewDebugPrinter(t, true),
			},
		})

		// Here we create a new instance without passphrase
		d := "test.cozycloud.cc.web_passphrase"
		_ = lifecycle.Destroy(d)
		inst, err := lifecycle.Create(&lifecycle.Options{
			Domain: d,
			Locale: "en",
			Email:  "alice@example.com",
		})
		require.NoError(t, err)
		require.False(t, inst.OnboardingFinished)

		// Should redirect to /auth/passphrase
		e.GET("/").
			WithQuery("registerToken", hex.EncodeToString(inst.RegisterToken)).
			WithHost(inst.Domain).
			WithRedirectPolicy(httpexpect.DontFollowRedirects).
			Expect().Status(303).
			Header("Location").Contains("/auth/passphrase?registerToken=")

		// Adding a passphrase and check if we are redirected to home
		pass := []byte("passphrase")
		err = lifecycle.RegisterPassphrase(inst, inst.RegisterToken, lifecycle.PassParameters{
			Pass:       pass,
			Iterations: 5000,
			Key:        "0.uRcMe+Mc2nmOet4yWx9BwA==|PGQhpYUlTUq/vBEDj1KOHVMlTIH1eecMl0j80+Zu0VRVfFa7X/MWKdVM6OM/NfSZicFEwaLWqpyBlOrBXhR+trkX/dPRnfwJD2B93hnLNGQ=",
		})
		assert.NoError(t, err)

		inst.OnboardingFinished = true

		e.GET("/").
			WithQuery("registerToken", hex.EncodeToString(inst.RegisterToken)).
			WithHost(domain).
			WithRedirectPolicy(httpexpect.DontFollowRedirects).
			Expect().Status(303).
			Header("Location").Contains("/auth/login")
	})

	t.Run("PassphraseOnboardingFinished", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		// Using the testInstance which had already been onboarded
		// Should redirect to home
		e.GET("/auth/passphrase").
			WithHost(domain).
			WithRedirectPolicy(httpexpect.DontFollowRedirects).
			Expect().Status(303).
			Header("Location").Equal("https://home.cozy.example.net/")
	})

	t.Run("PassphraseOnboardingBadRegisterToken", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		// Should render need_onboarding
		d := "test.cozycloud.cc.web_passphrase_bad_token"
		_ = lifecycle.Destroy(d)
		inst, err := lifecycle.Create(&lifecycle.Options{
			Domain: d,
			Locale: "en",
			Email:  "alice@example.com",
		})
		assert.NoError(t, err)
		assert.False(t, inst.OnboardingFinished)

		// Should redirect to /auth/passphrase
		e.GET("/auth/passphrase").
			WithQuery("registerToken", "coincoin").
			WithHost(inst.Domain).
			WithRedirectPolicy(httpexpect.DontFollowRedirects).
			Expect().Status(200).
			ContentType("text/html", "utf-8").
			Body().Contains("Your Twake has not been yet activated.")
	})

	t.Run("LoginOnboardingNotFinished", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		// Should render need_onboarding
		d := "test.cozycloud.cc.web_login_onboarding_not_finished"
		_ = lifecycle.Destroy(d)
		inst, err := lifecycle.Create(&lifecycle.Options{
			Domain: d,
			Locale: "en",
			Email:  "alice@example.com",
		})
		assert.NoError(t, err)
		assert.False(t, inst.OnboardingFinished)

		// Should redirect to /auth/passphrase
		e.GET("/auth/login").
			WithHost(inst.Domain).
			Expect().Status(200).
			ContentType("text/html", "utf-8").
			Body().Contains("Your Twake has not been yet activated.")
	})

	t.Run("ShowConfirmForm", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		body := e.GET("/auth/confirm").
			WithQuery("state", "342dd650-599b-0139-cfb0-543d7eb8149c").
			WithHost(domain).
			Expect().Status(200).
			ContentType("text/html", "utf-8").
			Body()

		body.Contains(`<input id="state" type="hidden" name="state" value="342dd650-599b-0139-cfb0-543d7eb8149c" />`)
		body.NotContains("myfragment")
	})

	t.Run("SendConfirmBadCSRFToken", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.POST("/auth/confirm").
			WithHeader("Accept", "application/json").
			WithFormField("passphrase", "MyPassphrase").
			WithFormField("csrf_token", "123456").
			WithFormField("state", "342dd650-599b-0139-cfb0-543d7eb8149c").
			WithCookie("__Host-_csrf", csrfToken).
			WithHost(domain).
			Expect().Status(403)
	})

	t.Run("SendConfirmBadPass", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		token := getConfirmCSRFToken(e)

		e.POST("/auth/confirm").
			WithHeader("Accept", "application/json").
			WithFormField("passphrase", "InvalidPassphrase"). // invalid
			WithFormField("csrf_token", token).
			WithFormField("state", "342dd650-599b-0139-cfb0-543d7eb8149c").
			WithCookie("__Host-_csrf", token).
			WithHost(domain).
			Expect().Status(401)
	})

	t.Run("SendConfirmOK", func(t *testing.T) {
		var confirmCode string

		t.Run("GetConfirmCode", func(t *testing.T) {
			e := testutils.CreateTestClient(t, ts.URL)

			token := getConfirmCSRFToken(e)

			obj := e.POST("/auth/confirm").
				WithHeader("Accept", "application/json").
				WithFormField("passphrase", "MyPassphrase").
				WithFormField("csrf_token", token).
				WithFormField("state", "342dd650-599b-0139-cfb0-543d7eb8149c").
				WithCookie("__Host-_csrf", token).
				WithHost(domain).
				Expect().Status(200).
				JSON().Object()

			redirect := obj.Value("redirect").String().Raw()

			u, err := url.Parse(redirect)
			assert.NoError(t, err)

			confirmCode = u.Query().Get("code")
			assert.NotEmpty(t, confirmCode)
			state := u.Query().Get("state")
			assert.Equal(t, "342dd650-599b-0139-cfb0-543d7eb8149c", state)
		})

		t.Run("ConfirmBadCode", func(t *testing.T) {
			e := testutils.CreateTestClient(t, ts.URL)

			e.GET("/auth/confirm/123456").
				WithHost(domain).
				Expect().Status(401)
		})

		t.Run("ConfirmCodeOK", func(t *testing.T) {
			e := testutils.CreateTestClient(t, ts.URL)

			e.GET("/auth/confirm/" + confirmCode).
				WithHost(domain).
				Expect().Status(204)
		})
	})

	t.Run("KonnectorTokens", func(t *testing.T) {
		konnSlug, err := setup.InstallMiniKonnector()
		require.NoError(t, err, "Could not install mini konnector.")

		t.Run("BuildKonnectorToken", func(t *testing.T) {
			e := testutils.CreateTestClient(t, ts.URL)

			// Create an flagship OAuth client
			oauthClient := oauth.Client{
				RedirectURIs: []string{"cozy://client"},
				ClientName:   "oauth-client",
				SoftwareID:   "github.com/cozy/cozy-stack/testing/client",
			}
			require.Nil(t, oauthClient.Create(testInstance, oauth.NotPending))
			storedClient, err := oauth.FindClient(testInstance, oauthClient.ClientID)
			require.NoError(t, err)
			require.NoError(t, storedClient.SetFlagship(testInstance))

			// Give it the maximal permission
			token, err := testInstance.MakeJWT(consts.AccessTokenAudience,
				oauthClient.ClientID, "*", "", time.Now())
			require.NoError(t, err)

			// Get konnector access_token
			konnToken := e.POST("/auth/tokens/konnectors/"+konnSlug).
				WithHeader("Accept", "application/json").
				WithHeader("Authorization", "Bearer "+token).
				WithHost(domain).
				Expect().Status(201).
				JSON().String().Raw()

			// Validate token
			claims := permission.Claims{}
			err = crypto.ParseJWT(konnToken, func(token *jwt.Token) (interface{}, error) {
				return testInstance.SessionSecret(), nil
			}, &claims)
			assert.NoError(t, err)
			assert.Equal(t, consts.KonnectorAudience, claims.Audience[0])
			assert.Equal(t, domain, claims.Issuer)
			assert.Equal(t, konnSlug, claims.Subject)
			assert.Equal(t, "", claims.Scope)
		})

		t.Run("BuildKonnectorTokenNotFlagshipApp", func(t *testing.T) {
			e := testutils.CreateTestClient(t, ts.URL)

			// Create an OAuth client
			oauthClient := oauth.Client{
				RedirectURIs: []string{"cozy://client"},
				ClientName:   "oauth-client",
				SoftwareID:   "github.com/cozy/cozy-stack/testing/client",
				Flagship:     false,
			}
			require.Nil(t, oauthClient.Create(testInstance, oauth.NotPending))

			// Give it the maximal permission
			token, err := testInstance.MakeJWT(consts.AccessTokenAudience,
				oauthClient.ClientID, "*", "", time.Now())
			require.NoError(t, err)

			e.POST("/auth/tokens/konnectors/"+konnSlug).
				WithHeader("Accept", "application/json").
				WithHeader("Authorization", "Bearer "+token).
				WithHost(domain).
				Expect().Status(403)
		})

		t.Run("BuildKonnectorTokenInvalidSlug", func(t *testing.T) {
			e := testutils.CreateTestClient(t, ts.URL)

			// Create an flagship OAuth client
			oauthClient := oauth.Client{
				RedirectURIs: []string{"cozy://client"},
				ClientName:   "oauth-client",
				SoftwareID:   "github.com/cozy/cozy-stack/testing/client",
			}
			require.Nil(t, oauthClient.Create(testInstance, oauth.NotPending))
			storedClient, err := oauth.FindClient(testInstance, oauthClient.ClientID)
			require.NoError(t, err)
			require.NoError(t, storedClient.SetFlagship(testInstance))

			// Give it the maximal permission
			token, err := testInstance.MakeJWT(consts.AccessTokenAudience,
				oauthClient.ClientID, "*", "", time.Now())
			require.NoError(t, err)

			e.POST("/auth/tokens/konnectors/missin").
				WithHeader("Accept", "application/json").
				WithHeader("Authorization", "Bearer "+token).
				WithHost(domain).
				Expect().Status(404)
		})
	})

	t.Run("Share by link protected by password", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		set := permission.Set{
			permission.Rule{Type: consts.Files, Title: "files"},
		}
		parent := &permission.Permission{
			Type:        permission.TypeWebapp,
			Permissions: set,
		}
		sourceID := "io.cozy.apps/drive"
		codes := map[string]string{"email": "123456789123456789"}
		shortcodes := map[string]string{"email": "123456"}
		md, err := metadata.NewWithApp("drive", "", permission.DocTypeVersion)
		require.NoError(t, err)
		subdoc := permission.Permission{
			Permissions: set,
			Password:    "the_password!",
			Metadata:    md,
		}
		perm, err := permission.CreateShareSet(testInstance, parent, sourceID, codes, shortcodes, subdoc, nil, false)
		require.NoError(t, err)

		e.POST("/auth/share-by-link/password").
			WithHeader("Accept", "application/json").
			WithFormField("perm_id", perm.ID()).
			WithFormField("password", "bad_password").
			WithHost(domain).
			Expect().Status(403)

		res := e.POST("/auth/share-by-link/password").
			WithHeader("Accept", "application/json").
			WithFormField("perm_id", perm.ID()).
			WithFormField("password", "the_password!").
			WithHost(domain).
			Expect().Status(200)

		res.Cookies().Length().Equal(1)
		res.Cookie("pass" + perm.ID()).Value().NotEmpty()

		tryPassword := func(permID, password string, status int) *httpexpect.Response {
			return e.POST("/auth/share-by-link/password").
				WithHeader("Accept", "application/json").
				WithFormField("perm_id", permID).
				WithFormField("password", password).
				WithHost(domain).
				Expect().Status(status)
		}

		// A success resets the counter of the link
		for i := 0; i < 9; i++ {
			tryPassword(perm.ID(), "bad_password", 403)
		}
		tryPassword(perm.ID(), "the_password!", 200)
		tryPassword(perm.ID(), "bad_password", 403)

		// Consecutive failures lock the link, even for the right password
		locked, err := permission.CreateShareSet(testInstance, parent, sourceID, codes, shortcodes, subdoc, nil, false)
		require.NoError(t, err)
		for i := 0; i < 10; i++ {
			tryPassword(locked.ID(), "bad_password", 403)
		}
		tryPassword(locked.ID(), "the_password!", 429).Cookies().IsEmpty()
	})

	t.Run("MagicLink", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		d := "test.cozycloud.cc.magic_link"
		_ = lifecycle.Destroy(d)
		magicLink := true
		inst, err := lifecycle.Create(&lifecycle.Options{
			Domain:    d,
			Locale:    "en",
			Email:     "alice@example.com",
			MagicLink: &magicLink,
		})
		require.NoError(t, err)
		t.Cleanup(func() { _ = lifecycle.Destroy(d) })

		t.Run("Failure", func(t *testing.T) {
			code := "badcode"

			e.GET("/auth/magic_link").
				WithHost(d).
				WithRedirectPolicy(httpexpect.DontFollowRedirects).
				WithQuery("code", code).
				Expect().Status(400)
		})

		t.Run("Success", func(t *testing.T) {
			code, err := lifecycle.CreateMagicLinkCode(inst)
			require.NoError(t, err)

			e.GET("/auth/magic_link").
				WithHost(d).
				WithRedirectPolicy(httpexpect.DontFollowRedirects).
				WithQuery("code", code).
				Expect().Status(303).
				Header("Location").Equal("https://home." + d + "/")
			assert.ErrorIs(t, lifecycle.CheckMagicLink(inst, code), lifecycle.ErrInvalidMagicLink)
			testutils.CreateTestClient(t, ts.URL).GET("/auth/magic_link").
				WithHost(d).WithQuery("code", code).Expect().Status(400)
		})

		t.Run("Flagship", func(t *testing.T) {
			oauthClient := &oauth.Client{
				RedirectURIs:    []string{"cozy://flagship"},
				ClientName:      "Cozy Flagship",
				ClientKind:      "mobile",
				SoftwareID:      "cozy-flagship",
				SoftwareVersion: "0.1.0",
			}

			require.Nil(t, oauthClient.Create(inst))
			client, err := oauth.FindClient(inst, oauthClient.ClientID)
			require.NoError(t, err)
			client.CertifiedFromStore = true
			require.NoError(t, client.SetFlagship(inst))

			code, err := lifecycle.CreateMagicLinkCode(inst)
			require.NoError(t, err)

			obj := e.POST("/auth/magic_link/flagship").
				WithHost(d).
				WithHeader("Accept", "application/json").
				WithJSON(map[string]string{
					"magic_code":    code,
					"client_id":     client.CouchID,
					"client_secret": client.ClientSecret,
				}).
				Expect().Status(200).
				JSON().Object()

			obj.Value("access_token").String().NotEmpty()
			obj.Value("refresh_token").String().NotEmpty()
			obj.ValueEqual("scope", "*")
			obj.ValueEqual("token_type", "bearer")
			assert.ErrorIs(t, lifecycle.CheckMagicLink(inst, code), lifecycle.ErrInvalidMagicLink)
		})

		t.Run("TwoFactor", func(t *testing.T) {
			require.NoError(t, lifecycle.ForceUpdatePassphrase(inst, []byte("magic-link-password"),
				lifecycle.PassParameters{Pass: []byte("magic-link-password"), Iterations: 5000}))
			require.NoError(t, lifecycle.UpdateAuthMode(inst, instance.TwoFactorMail))
			code, err := lifecycle.CreateMagicLinkCode(inst)
			require.NoError(t, err)
			client := testutils.CreateTestClient(t, ts.URL)
			csrf := client.GET("/auth/magic_link").WithHost(d).WithQuery("code", code).
				Expect().Status(200).Cookie("__Host-_csrf").Value().Raw()
			require.NoError(t, lifecycle.CheckMagicLink(inst, code))
			client.POST("/auth/magic_link/twofactor").WithHost(d).
				WithCookie("__Host-_csrf", csrf).WithFormField("csrf_token", csrf).
				WithFormField("magic_code", code).WithFormField("passphrase", "wrong").
				Expect().Status(401)
			require.NoError(t, lifecycle.CheckMagicLink(inst, code))
			client.POST("/auth/magic_link/twofactor").WithHost(d).
				WithCookie("__Host-_csrf", csrf).WithFormField("csrf_token", csrf).
				WithFormField("magic_code", code).WithFormField("passphrase", "magic-link-password").
				Expect().Status(200)
			assert.ErrorIs(t, lifecycle.CheckMagicLink(inst, code), lifecycle.ErrInvalidMagicLink)
		})
	})
}

func TestTokenExchange(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	conf := config.GetConfig()
	couchTransport := &tokenExchangeCouchDBTransport{RoundTripper: conf.CouchDB.Client.Transport}
	if couchTransport.RoundTripper == nil {
		couchTransport.RoundTripper = http.DefaultTransport
	}
	conf.CouchDB.Client.Transport = couchTransport
	conf.Assets = "../../assets"
	_ = web.LoadSupportedLocales()
	if _, err := couchdb.CheckStatus(context.Background()); err != nil {
		t.Skip("couchdb is required for this test")
	}

	privateKey, kid, jwksURL := newTokenExchangeSigningKey(t)
	const (
		contextName           = "token-exchange-test"
		clientID              = "cozy-twake-int"
		appTokenAudience      = "twake-mail-web"
		appTokenAppSlug       = "mail"
		appTokenSoftwareID    = "registry://mail"
		appTokenClientURLFlag = "twake_mail_url"
		issuer                = "https://sign-up.example.com/"
	)
	appManifest := makeTokenExchangeAppManifest(appTokenAppSlug, appTokenClientURLFlag)
	appRegistry := newTokenExchangeRegistry(t, appTokenAppSlug, appManifest)
	appRegistryURL, err := url.Parse(appRegistry.URL)
	require.NoError(t, err)

	oidcConfig := makeTokenExchangeOIDCConfig(issuer, clientID, jwksURL)
	oidcConfig["allow_custom_instance"] = true
	oidcConfig["allow_app_token_exchange"] = true
	oidcConfig["app_token_exchange"] = map[string]interface{}{
		appTokenAudience: map[string]interface{}{
			"software_id": appTokenSoftwareID,
		},
	}
	conf.Authentication = map[string]interface{}{
		contextName: map[string]interface{}{
			"oidc": oidcConfig,
		},
	}
	conf.Contexts = map[string]interface{}{
		config.DefaultInstanceContext: map[string]interface{}{},
		contextName: map[string]interface{}{
			"public_domain_suffix": " STG.LIN-SAAS.COM. ",
		},
	}
	if conf.Registries == nil {
		conf.Registries = map[string][]*url.URL{}
	}
	conf.Registries[contextName] = []*url.URL{appRegistryURL}

	setup := testutils.NewSetup(t, t.Name())

	testInstance := setup.GetTestInstance(&lifecycle.Options{
		Domain:      "token-exchange.cozy.example.net",
		OrgDomain:   "example.com",
		OrgID:       "myorg123",
		ContextName: contextName,
		Email:       "token-exchange@example.com",
		OIDCID:      "mail-user",
	})
	installTokenExchangeWebapp(t, testInstance, appManifest)
	ownerSetup := testutils.NewSetup(t, t.Name()+"Owner")
	ownerSetup.GetTestInstance(&lifecycle.Options{
		Domain:      "theopoizatzatteocorpcc2acd.stg.lin-saas.com",
		OrgDomain:   testInstance.OrgDomain,
		OrgID:       testInstance.OrgID,
		ContextName: contextName,
		Email:       "owner@example.com",
	})
	otherOrgSetup := testutils.NewSetup(t, t.Name()+"OtherOrg")
	otherOrgSetup.GetTestInstance(&lifecycle.Options{
		Domain:      "otherowner.stg.lin-saas.com",
		OrgDomain:   "other.example.com",
		OrgID:       "otherorg123",
		ContextName: contextName,
		Email:       "other-owner@example.com",
	})

	ts := setup.GetTestServer("/test", fakeAPI, func(r *echo.Echo) *echo.Echo {
		handler, err := web.CreateSubdomainProxy(r, &stack.Services{}, apps.Serve)
		require.NoError(t, err, "Cant start subdomain proxy")
		return handler
	})
	ts.Config.Handler.(*echo.Echo).HTTPErrorHandler = errors.ErrorHandler
	require.NoError(t, dynamic.InitDynamicAssetFS(config.FsURL().String()), "Could not init dynamic FS")

	e := testutils.CreateTestClient(t, ts.URL)
	withAppTokenInstanceClaim := func(t *testing.T, claim string) {
		appExchange := oidcConfig["app_token_exchange"].(map[string]interface{})
		appConfig := appExchange[appTokenAudience].(map[string]interface{})
		previous, hadPrevious := appConfig["instance_claim"]
		appConfig["instance_claim"] = claim
		t.Cleanup(func() {
			if hadPrevious {
				appConfig["instance_claim"] = previous
				return
			}
			delete(appConfig, "instance_claim")
		})
	}
	exchange := func(t *testing.T, sid, exchangeType, scope, origin string, status int) *httpexpect.Object {
		t.Helper()
		audience := clientID
		if exchangeType == "app" {
			audience = appTokenAudience
		}
		idToken := makeTokenExchangeSignedJWT(t, privateKey, kid, map[string]interface{}{
			"iss": issuer, "aud": []string{audience}, "sub": "mail-user", "sid": sid,
			"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
			"org_id": testInstance.OrgID, "org_domain": testInstance.OrgDomain, "org_role": "owner",
		})
		response := httpexpect.WithConfig(httpexpect.Config{
			BaseURL: ts.URL, Reporter: httpexpect.NewAssertReporter(t),
		}).POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithHeader("Origin", origin).
			WithJSON(map[string]string{"id_token": idToken, "exchange_type": exchangeType, "scope": scope}).
			Expect().Status(status)
		if status != http.StatusOK {
			return nil
		}
		return response.JSON().Object()
	}

	t.Run("RequiresMandatoryParameters", func(t *testing.T) {
		e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithJSON(map[string]string{}).
			Expect().
			Status(http.StatusBadRequest).
			JSON().Object().
			ValueEqual("error", "the id_token parameter is mandatory")
	})

	t.Run("RejectsInvalidExchangeType", func(t *testing.T) {
		e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithJSON(map[string]string{
				"id_token":      "not-a-token",
				"exchange_type": "user",
			}).
			Expect().
			Status(http.StatusBadRequest).
			JSON().Object().
			ValueEqual("error", `exchange_type "user" is not allowed`)
	})

	t.Run("AllowsOrgDomainOrigins", func(t *testing.T) {
		for _, origin := range []string{
			"https://example.com",
			"https://admin.example.com",
			"https://workspace.sales.example.com",
		} {
			resp := e.OPTIONS("/auth/token_exchange").
				WithHost(testInstance.Domain).
				WithHeader("Origin", origin).
				WithHeader("Access-Control-Request-Headers", "content-type").
				Expect().
				Status(http.StatusNoContent)

			resp.Header("Access-Control-Allow-Origin").Equal(origin)
			resp.Header("Access-Control-Allow-Methods").Equal(http.MethodPost)
			resp.Header("Access-Control-Allow-Headers").Equal("content-type")
		}
	})

	t.Run("AllowsAdminPanelPublicDomainSuffixOrigin", func(t *testing.T) {
		origin := "https://theopoizatzatteocorpcc2acd-admin.stg.lin-saas.com"
		resp := e.OPTIONS("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Origin", origin).
			WithHeader("Access-Control-Request-Headers", "content-type").
			Expect().
			Status(http.StatusNoContent)

		resp.Header("Access-Control-Allow-Origin").Equal(origin)
		resp.Header("Access-Control-Allow-Methods").Equal(http.MethodPost)
		resp.Header("Access-Control-Allow-Headers").Equal("content-type")
		resp.Header("Access-Control-Allow-Credentials").Equal("true")
	})

	t.Run("AllowsAppSubdomainOriginWhenAppExchangeEnabled", func(t *testing.T) {
		origin := "https://mail." + testInstance.Domain
		resp := e.OPTIONS("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Origin", origin).
			WithHeader("Access-Control-Request-Headers", "content-type").
			Expect().
			Status(http.StatusNoContent)

		resp.Header("Access-Control-Allow-Origin").Equal(origin)
		resp.Header("Access-Control-Allow-Methods").Equal(http.MethodPost)
		resp.Header("Access-Control-Allow-Headers").Equal("content-type")
		resp.Header("Access-Control-Allow-Credentials").Equal("true")
	})

	t.Run("AllowsAppClientURLFlagOrigin", func(t *testing.T) {
		const twakeMailURL = "https://mail.stg.lin-saas.com"
		testutils.WithFlag(t, testInstance, appTokenClientURLFlag, twakeMailURL)

		resp := e.OPTIONS("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Origin", twakeMailURL).
			WithHeader("Access-Control-Request-Headers", "content-type").
			Expect().
			Status(http.StatusNoContent)

		resp.Header("Access-Control-Allow-Origin").Equal(twakeMailURL)
		resp.Header("Access-Control-Allow-Methods").Equal(http.MethodPost)
		resp.Header("Access-Control-Allow-Headers").Equal("content-type")
		resp.Header("Access-Control-Allow-Credentials").Equal("true")
	})

	t.Run("AllowsRefreshingTheTokenFromAppClientURLFlagOrigin", func(t *testing.T) {
		const twakeMailURL = "https://mail.stg.lin-saas.com"
		testutils.WithFlag(t, testInstance, appTokenClientURLFlag, twakeMailURL)

		preflight := e.OPTIONS("/auth/access_token").
			WithHost(testInstance.Domain).
			WithHeader("Origin", twakeMailURL).
			Expect().
			Status(http.StatusNoContent)
		preflight.Header("Access-Control-Allow-Origin").Equal(twakeMailURL)
		preflight.Header("Access-Control-Allow-Methods").Equal(http.MethodPost)

		resp := e.POST("/auth/access_token").
			WithHost(testInstance.Domain).
			WithHeader("Origin", twakeMailURL).
			WithFormField("grant_type", "refresh_token").
			WithFormField("client_id", "unknown").
			WithFormField("client_secret", "unknown").
			WithFormField("refresh_token", "foo").
			Expect().
			Status(http.StatusBadRequest)
		resp.Header("Access-Control-Allow-Origin").Equal(twakeMailURL)
	})

	t.Run("RejectsRefreshingTheTokenFromUnknownOrigin", func(t *testing.T) {
		const origin = "https://evil.example.org"

		e.OPTIONS("/auth/access_token").
			WithHost(testInstance.Domain).
			WithHeader("Origin", origin).
			Expect().
			Status(http.StatusForbidden)

		e.POST("/auth/access_token").
			WithHost(testInstance.Domain).
			WithHeader("Origin", origin).
			WithFormField("grant_type", "refresh_token").
			WithFormField("client_id", "unknown").
			WithFormField("client_secret", "unknown").
			WithFormField("refresh_token", "foo").
			Expect().
			Status(http.StatusBadRequest).
			Header("Access-Control-Allow-Origin").Empty()
	})

	t.Run("RejectsAppClientURLFlagOriginWhenFlagInvalid", func(t *testing.T) {
		const twakeMailURL = "https://mail.stg.lin-saas.com"
		testutils.WithFlag(t, testInstance, appTokenClientURLFlag, twakeMailURL)

		e.OPTIONS("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Origin", "https://chat.stg.lin-saas.com").
			WithHeader("Access-Control-Request-Headers", "content-type").
			Expect().
			Status(http.StatusForbidden).
			Header("Access-Control-Allow-Origin").Empty()
	})

	t.Run("RejectsAppClientURLFlagOriginWhenFlagUnset", func(t *testing.T) {
		e.OPTIONS("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Origin", "https://mail.stg.lin-saas.com").
			WithHeader("Access-Control-Request-Headers", "content-type").
			Expect().
			Status(http.StatusForbidden).
			Header("Access-Control-Allow-Origin").Empty()
	})

	t.Run("RejectsAppClientURLFlagOriginWhenFlagNotAnUrl", func(t *testing.T) {
		testutils.WithFlag(t, testInstance, appTokenClientURLFlag, "not-a-url")

		e.OPTIONS("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Origin", "https://mail.stg.lin-saas.com").
			WithHeader("Access-Control-Request-Headers", "content-type").
			Expect().
			Status(http.StatusForbidden).
			Header("Access-Control-Allow-Origin").Empty()
	})

	t.Run("RejectsAdminPanelPublicDomainSuffixOriginFromDifferentOrg", func(t *testing.T) {
		e.OPTIONS("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Origin", "https://otherowner-admin.stg.lin-saas.com").
			Expect().
			Status(http.StatusForbidden).
			Header("Access-Control-Allow-Origin").Empty()
	})

	t.Run("RejectsNonAdminPublicDomainSuffixOrigin", func(t *testing.T) {
		e.OPTIONS("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Origin", "https://theopoizatzatteocorpcc2acd.stg.lin-saas.com").
			Expect().
			Status(http.StatusForbidden).
			Header("Access-Control-Allow-Origin").Empty()
	})

	t.Run("RejectsNestedAdminPanelPublicDomainSuffixOrigin", func(t *testing.T) {
		e.OPTIONS("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Origin", "https://workspace.theopoizatzatteocorpcc2acd-admin.stg.lin-saas.com").
			Expect().
			Status(http.StatusForbidden).
			Header("Access-Control-Allow-Origin").Empty()
	})

	t.Run("RejectsHTTPAdminPanelPublicDomainSuffixOrigin", func(t *testing.T) {
		e.OPTIONS("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Origin", "http://theopoizatzatteocorpcc2acd-admin.stg.lin-saas.com").
			Expect().
			Status(http.StatusForbidden).
			Header("Access-Control-Allow-Origin").Empty()
	})

	t.Run("RejectsAdminPanelPublicDomainSuffixOriginWhenSuffixUnset", func(t *testing.T) {
		oldContexts := conf.Contexts
		conf.Contexts = map[string]interface{}{
			config.DefaultInstanceContext: map[string]interface{}{},
			contextName:                   map[string]interface{}{},
		}
		defer func() { conf.Contexts = oldContexts }()

		e.OPTIONS("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Origin", "https://theopoizatzatteocorpcc2acd-admin.stg.lin-saas.com").
			Expect().
			Status(http.StatusForbidden).
			Header("Access-Control-Allow-Origin").Empty()
	})

	t.Run("RejectsOtherOrigins", func(t *testing.T) {
		e.OPTIONS("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Origin", "https://admin.other.com").
			Expect().
			Status(http.StatusForbidden).
			Header("Access-Control-Allow-Origin").Empty()
	})

	t.Run("ExchangesToken", func(t *testing.T) {
		idToken := makeTokenExchangeSignedJWT(t, privateKey, kid, map[string]interface{}{
			"iss":        issuer,
			"aud":        []string{clientID},
			"azp":        clientID,
			"sub":        "admin-user",
			"sid":        "admin-user-sid",
			"iat":        time.Now().Unix(),
			"exp":        time.Now().Add(time.Hour).Unix(),
			"org_id":     testInstance.OrgID,
			"org_domain": testInstance.OrgDomain,
			"org_role":   "owner",
		})

		resp := e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithHeader("Origin", "https://admin.example.com").
			WithJSON(map[string]string{
				"id_token": idToken,
				"scope":    "io.cozy.files",
			}).
			Expect().
			Status(http.StatusOK)
		resp.Header("Cache-Control").Equal("no-store")
		resp.Header("Pragma").Equal("no-cache")
		resp.Header("Access-Control-Allow-Origin").Equal("https://admin.example.com")
		obj := resp.JSON().Object()

		clientIDValue := obj.Value("client_id").String().Raw()
		clientSecretValue := obj.Value("client_secret").String().Raw()
		registrationToken := obj.Value("registration_access_token").String().Raw()
		accessToken := obj.Value("access_token").String().Raw()
		refreshToken := obj.Value("refresh_token").String().Raw()

		obj.ValueEqual("token_type", "bearer")
		obj.ValueEqual("scope", "io.cozy.files")
		require.NotEmpty(t, clientIDValue)
		require.NotEmpty(t, clientSecretValue)
		require.NotEmpty(t, registrationToken)
		assertValidToken(t, testInstance, accessToken, consts.AccessTokenAudience, clientIDValue, "io.cozy.files")
		assertValidToken(t, testInstance, refreshToken, consts.RefreshTokenAudience, clientIDValue, "io.cozy.files")

		client, err := oauth.FindClient(testInstance, clientIDValue)
		require.NoError(t, err)
		require.Equal(t, clientIDValue, client.ClientID)
		require.Equal(t, clientSecretValue, client.ClientSecret)
		require.False(t, client.Pending)
		require.Equal(t, []string{"https://admin.example.com"}, client.RedirectURIs)
	})

	t.Run("ExchangesAppTokenWithLinkedAppScope", func(t *testing.T) {
		const sid = "mail-app-sid-123"
		idToken := makeTokenExchangeSignedJWT(t, privateKey, kid, map[string]interface{}{
			"iss": issuer,
			"aud": []string{appTokenAudience},
			"sub": "mail-user",
			"sid": sid,
			"iat": time.Now().Unix(),
			"exp": time.Now().Add(time.Hour).Unix(),
		})

		resp := e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithHeader("Origin", "https://mail."+testInstance.Domain).
			WithJSON(map[string]string{
				"id_token":      idToken,
				"exchange_type": "app",
			}).
			Expect().
			Status(http.StatusOK)
		resp.Header("Cache-Control").Equal("no-store")
		resp.Header("Pragma").Equal("no-cache")
		resp.Header("Access-Control-Allow-Origin").Equal("https://mail." + testInstance.Domain)
		obj := resp.JSON().Object()

		clientIDValue := obj.Value("client_id").String().Raw()
		clientSecretValue := obj.Value("client_secret").String().Raw()
		registrationToken := obj.Value("registration_access_token").String().Raw()
		accessToken := obj.Value("access_token").String().Raw()
		refreshToken := obj.Value("refresh_token").String().Raw()
		scope := oauth.BuildLinkedAppScope(appTokenAppSlug)

		obj.ValueEqual("token_type", "bearer")
		obj.ValueEqual("scope", scope)
		require.NotEmpty(t, clientIDValue)
		require.NotEmpty(t, clientSecretValue)
		require.NotEmpty(t, registrationToken)
		assertValidToken(t, testInstance, accessToken, consts.AccessTokenAudience, clientIDValue, scope)
		assertValidToken(t, testInstance, refreshToken, consts.RefreshTokenAudience, clientIDValue, scope)

		client, err := oauth.FindClient(testInstance, clientIDValue)
		require.NoError(t, err)
		require.Equal(t, appTokenSoftwareID, client.SoftwareID)
		require.Equal(t, "Twake Mail", client.ClientName)
		require.Equal(t, sid, client.OIDCSessionID)
		require.False(t, client.Pending)
		require.Equal(t, []string{"https://mail." + testInstance.Domain}, client.RedirectURIs)

		boundClients, err := oidcbinding.ListOAuthClients(contextName, sid)
		require.NoError(t, err)
		require.Len(t, boundClients, 1)
		require.Equal(t, clientIDValue, boundClients[0].OAuthClientID)
	})

	t.Run("ExchangesAppTokenFromClientURLFlagOrigin", func(t *testing.T) {
		const (
			sid          = "mail-app-sid-client-url-flag"
			twakeMailURL = "https://mail.stg.lin-saas.com"
		)
		testutils.WithFlag(t, testInstance, appTokenClientURLFlag, twakeMailURL)
		idToken := makeTokenExchangeSignedJWT(t, privateKey, kid, map[string]interface{}{
			"iss": issuer,
			"aud": []string{appTokenAudience},
			"sub": "mail-user",
			"sid": sid,
			"iat": time.Now().Unix(),
			"exp": time.Now().Add(time.Hour).Unix(),
		})

		resp := e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithHeader("Origin", twakeMailURL).
			WithJSON(map[string]string{
				"id_token":      idToken,
				"exchange_type": "app",
			}).
			Expect().
			Status(http.StatusOK)
		resp.Header("Access-Control-Allow-Origin").Equal(twakeMailURL)
		obj := resp.JSON().Object()

		clientIDValue := obj.Value("client_id").String().Raw()
		accessToken := obj.Value("access_token").String().Raw()
		refreshToken := obj.Value("refresh_token").String().Raw()
		scope := oauth.BuildLinkedAppScope(appTokenAppSlug)

		obj.ValueEqual("token_type", "bearer")
		obj.ValueEqual("scope", scope)
		assertValidToken(t, testInstance, accessToken, consts.AccessTokenAudience, clientIDValue, scope)
		assertValidToken(t, testInstance, refreshToken, consts.RefreshTokenAudience, clientIDValue, scope)

		client, err := oauth.FindClient(testInstance, clientIDValue)
		require.NoError(t, err)
		require.Equal(t, appTokenSoftwareID, client.SoftwareID)
		require.Equal(t, sid, client.OIDCSessionID)
		require.Equal(t, []string{"https://mail." + testInstance.Domain}, client.RedirectURIs)
	})

	t.Run("ExchangesAppTokenWithInstanceClaim", func(t *testing.T) {
		withAppTokenInstanceClaim(t, " workplaceFqdn ")
		const sid = "mail-app-sid-instance-claim"
		idToken := makeTokenExchangeSignedJWT(t, privateKey, kid, map[string]interface{}{
			"iss":           issuer,
			"aud":           []string{appTokenAudience},
			"sub":           "mail-user@on.cozy.lin-saas.com",
			"sid":           sid,
			"iat":           time.Now().Unix(),
			"exp":           time.Now().Add(time.Hour).Unix(),
			"workplaceFqdn": testInstance.Domain,
		})

		resp := e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithHeader("Origin", "https://mail."+testInstance.Domain).
			WithJSON(map[string]string{
				"id_token":      idToken,
				"exchange_type": "app",
			}).
			Expect().
			Status(http.StatusOK)
		obj := resp.JSON().Object()
		clientIDValue := obj.Value("client_id").String().Raw()
		scope := oauth.BuildLinkedAppScope(appTokenAppSlug)

		obj.ValueEqual("token_type", "bearer")
		obj.ValueEqual("scope", scope)
		client, err := oauth.FindClient(testInstance, clientIDValue)
		require.NoError(t, err)
		require.Equal(t, appTokenSoftwareID, client.SoftwareID)
		require.Equal(t, sid, client.OIDCSessionID)
		require.Equal(t, []string{"https://mail." + testInstance.Domain}, client.RedirectURIs)
	})

	t.Run("RejectsAppTokenWithInstanceClaimMismatch", func(t *testing.T) {
		withAppTokenInstanceClaim(t, "workplaceFqdn")
		actualDomain := "other." + testInstance.Domain
		idToken := makeTokenExchangeSignedJWT(t, privateKey, kid, map[string]interface{}{
			"iss":           issuer,
			"aud":           []string{appTokenAudience},
			"sub":           "mail-user@on.cozy.lin-saas.com",
			"sid":           "mail-app-sid-instance-claim-mismatch",
			"iat":           time.Now().Unix(),
			"exp":           time.Now().Add(time.Hour).Unix(),
			"workplaceFqdn": actualDomain,
		})

		e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithHeader("Origin", "https://mail."+testInstance.Domain).
			WithJSON(map[string]string{
				"id_token":      idToken,
				"exchange_type": "app",
			}).
			Expect().
			Status(http.StatusBadRequest).
			JSON().Object().
			ValueEqual("error", "OIDC Domain Mismatch "+testInstance.Domain+" "+actualDomain)
	})

	t.Run("RejectsAppTokenWithoutExchangeTypeAsAdmin", func(t *testing.T) {
		idToken := makeTokenExchangeSignedJWT(t, privateKey, kid, map[string]interface{}{
			"iss": issuer,
			"aud": []string{appTokenAudience},
			"sub": "mail-user",
			"sid": "mail-app-sid-default-admin",
			"iat": time.Now().Unix(),
			"exp": time.Now().Add(time.Hour).Unix(),
		})

		e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithHeader("Origin", "https://mail."+testInstance.Domain).
			WithJSON(map[string]string{
				"id_token": idToken,
				"scope":    "io.cozy.files",
			}).
			Expect().
			Status(http.StatusBadRequest).
			JSON().Object().
			ValueEqual("error", "admin authorization is required")
	})

	t.Run("ExchangesTokenIssuedToAConfiguredApp", func(t *testing.T) {
		idToken := makeTokenExchangeSignedJWT(t, privateKey, kid, map[string]interface{}{
			"iss":        issuer,
			"aud":        []string{"admin", clientID},
			"azp":        "admin",
			"sub":        "admin-user",
			"sid":        "admin-client-sid",
			"iat":        time.Now().Unix(),
			"exp":        time.Now().Add(time.Hour).Unix(),
			"org_id":     testInstance.OrgID,
			"org_domain": testInstance.OrgDomain,
			"org_role":   "owner",
		})
		exchange := func(status int) *httpexpect.Response {
			return e.POST("/auth/token_exchange").
				WithHost(testInstance.Domain).
				WithHeader("Accept", "application/json").
				WithHeader("Origin", "https://admin.example.com").
				WithJSON(map[string]string{
					"id_token": idToken,
					"scope":    "io.cozy.files",
				}).
				Expect().
				Status(status)
		}

		exchange(http.StatusBadRequest).JSON().Object().
			ValueEqual("error", "invalid token audience")

		entries := oidcConfig["app_token_exchange"].(map[string]interface{})
		entries["admin"] = map[string]interface{}{"software_id": "registry://admin"}
		t.Cleanup(func() { delete(entries, "admin") })

		exchange(http.StatusOK).JSON().Object().
			ValueEqual("scope", "io.cozy.files")
	})

	t.Run("RejectsAppTokenScopeParameter", func(t *testing.T) {
		idToken := makeTokenExchangeSignedJWT(t, privateKey, kid, map[string]interface{}{
			"iss": issuer,
			"aud": []string{appTokenAudience},
			"sub": "mail-user",
			"sid": "mail-app-sid-scope",
			"iat": time.Now().Unix(),
			"exp": time.Now().Add(time.Hour).Unix(),
		})

		e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithHeader("Origin", "https://mail."+testInstance.Domain).
			WithJSON(map[string]string{
				"id_token":      idToken,
				"scope":         "io.cozy.files",
				"exchange_type": "app",
			}).
			Expect().
			Status(http.StatusBadRequest).
			JSON().Object().
			ValueEqual("error", "scope is not allowed for app token exchange")
	})

	t.Run("RejectsAppTokenWithoutSID", func(t *testing.T) {
		idToken := makeTokenExchangeSignedJWT(t, privateKey, kid, map[string]interface{}{
			"iss": issuer,
			"aud": []string{appTokenAudience},
			"sub": "mail-user",
			"iat": time.Now().Unix(),
			"exp": time.Now().Add(time.Hour).Unix(),
		})

		e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithHeader("Origin", "https://mail."+testInstance.Domain).
			WithJSON(map[string]string{
				"id_token":      idToken,
				"exchange_type": "app",
			}).
			Expect().
			Status(http.StatusBadRequest).
			JSON().Object().
			ValueEqual("error", "sid claim is required")
	})

	t.Run("RejectsAppTokenWithOIDCIDMismatch", func(t *testing.T) {
		idToken := makeTokenExchangeSignedJWT(t, privateKey, kid, map[string]interface{}{
			"iss": issuer,
			"aud": []string{appTokenAudience},
			"sub": "other-mail-user",
			"sid": "mail-app-sid-oidc-id",
			"iat": time.Now().Unix(),
			"exp": time.Now().Add(time.Hour).Unix(),
		})

		e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithHeader("Origin", "https://mail."+testInstance.Domain).
			WithJSON(map[string]string{
				"id_token":      idToken,
				"exchange_type": "app",
			}).
			Expect().
			Status(http.StatusBadRequest).
			JSON().Object().
			ValueEqual("error", "OIDC Domain Mismatch "+testInstance.Domain+" other-mail-user")
	})

	t.Run("RejectsAppTokenWhenAppExchangeDisabled", func(t *testing.T) {
		oidcConfig["allow_app_token_exchange"] = false
		defer func() { oidcConfig["allow_app_token_exchange"] = true }()

		idToken := makeTokenExchangeSignedJWT(t, privateKey, kid, map[string]interface{}{
			"iss": issuer,
			"aud": []string{appTokenAudience},
			"sub": "mail-user",
			"sid": "mail-app-sid-disabled",
			"iat": time.Now().Unix(),
			"exp": time.Now().Add(time.Hour).Unix(),
		})

		e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithHeader("Origin", "https://admin.example.com").
			WithJSON(map[string]string{
				"id_token":      idToken,
				"exchange_type": "app",
			}).
			Expect().
			Status(http.StatusBadRequest).
			JSON().Object().
			ValueEqual("error", "this endpoint is not enabled")
	})

	t.Run("BindsExchangedClientToOIDCSID", func(t *testing.T) {
		const sid = "token-exchange-sid-123"
		idToken := makeTokenExchangeSignedJWT(t, privateKey, kid, map[string]interface{}{
			"iss":        issuer,
			"aud":        []string{clientID},
			"sub":        "admin-user-bound",
			"sid":        sid,
			"iat":        time.Now().Unix(),
			"exp":        time.Now().Add(time.Hour).Unix(),
			"org_id":     testInstance.OrgID,
			"org_domain": testInstance.OrgDomain,
			"org_role":   "owner",
		})

		obj := e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithHeader("Origin", "https://admin.example.com").
			WithJSON(map[string]string{
				"id_token": idToken,
				"scope":    "io.cozy.files",
			}).
			Expect().
			Status(http.StatusOK).
			JSON().Object()

		clientIDValue := obj.Value("client_id").String().Raw()
		client, err := oauth.FindClient(testInstance, clientIDValue)
		require.NoError(t, err)
		require.Equal(t, sid, client.OIDCSessionID)

		boundClients, err := oidcbinding.ListOAuthClients(contextName, sid)
		require.NoError(t, err)
		require.Len(t, boundClients, 1)
		require.Equal(t, contextName, boundClients[0].OIDCProviderKey)
		require.Equal(t, testInstance.Domain, boundClients[0].Domain)
		require.Equal(t, clientIDValue, boundClients[0].OAuthClientID)
	})

	t.Run("AcceptsAdminOrgRole", func(t *testing.T) {
		idToken := makeTokenExchangeSignedJWT(t, privateKey, kid, map[string]interface{}{
			"iss":        issuer,
			"aud":        []string{clientID},
			"sub":        "admin-user-role",
			"sid":        "admin-user-role-sid",
			"iat":        time.Now().Unix(),
			"exp":        time.Now().Add(time.Hour).Unix(),
			"org_id":     testInstance.OrgID,
			"org_domain": testInstance.OrgDomain,
			"org_role":   "admin",
		})

		e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithHeader("Origin", "https://admin.example.com").
			WithJSON(map[string]string{
				"id_token": idToken,
				"scope":    "io.cozy.files",
			}).
			Expect().
			Status(http.StatusOK)
	})

	t.Run("RevokesExchangedClientIndependently", func(t *testing.T) {
		idToken := makeTokenExchangeSignedJWT(t, privateKey, kid, map[string]interface{}{
			"iss":        issuer,
			"aud":        []string{clientID},
			"sub":        "admin-user-revoke",
			"sid":        "admin-user-revoke-sid",
			"iat":        time.Now().Unix(),
			"exp":        time.Now().Add(time.Hour).Unix(),
			"org_id":     testInstance.OrgID,
			"org_domain": testInstance.OrgDomain,
			"org_role":   "owner",
		})

		obj := e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithHeader("Origin", "https://admin.example.com").
			WithJSON(map[string]string{
				"id_token": idToken,
				"scope":    "io.cozy.files",
			}).
			Expect().
			Status(http.StatusOK).
			JSON().Object()

		clientIDValue := obj.Value("client_id").String().Raw()
		registrationToken := obj.Value("registration_access_token").String().Raw()

		e.DELETE("/auth/register/"+clientIDValue).
			WithHost(testInstance.Domain).
			WithHeader("Authorization", "Bearer "+registrationToken).
			Expect().
			Status(http.StatusNoContent)

		_, err := oauth.FindClient(testInstance, clientIDValue)
		require.Error(t, err)
		require.True(t, couchdb.IsNotFoundError(err))
	})

	t.Run("CreatesIndependentOAuthClients", func(t *testing.T) {
		firstToken := makeTokenExchangeSignedJWT(t, privateKey, kid, map[string]interface{}{
			"iss":        issuer,
			"aud":        []string{clientID},
			"sub":        "admin-user-1",
			"sid":        "admin-user-1-sid",
			"iat":        time.Now().Unix(),
			"exp":        time.Now().Add(time.Hour).Unix(),
			"org_id":     testInstance.OrgID,
			"org_domain": testInstance.OrgDomain,
			"org_role":   "owner",
		})
		secondToken := makeTokenExchangeSignedJWT(t, privateKey, kid, map[string]interface{}{
			"iss":        issuer,
			"aud":        []string{clientID},
			"sub":        "admin-user-2",
			"sid":        "admin-user-2-sid",
			"iat":        time.Now().Unix(),
			"exp":        time.Now().Add(time.Hour).Unix(),
			"org_id":     testInstance.OrgID,
			"org_domain": testInstance.OrgDomain,
			"org_role":   "owner",
		})

		first := e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithHeader("Origin", "https://admin.example.com").
			WithJSON(map[string]string{
				"id_token": firstToken,
				"scope":    "io.cozy.files",
			}).
			Expect().
			Status(http.StatusOK).
			JSON().Object()

		second := e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithHeader("Origin", "https://workspace.sales.example.com").
			WithJSON(map[string]string{
				"id_token": secondToken,
				"scope":    "io.cozy.files",
			}).
			Expect().
			Status(http.StatusOK).
			JSON().Object()

		firstClientID := first.Value("client_id").String().Raw()
		firstClientSecret := first.Value("client_secret").String().Raw()
		firstRegistrationToken := first.Value("registration_access_token").String().Raw()
		secondClientID := second.Value("client_id").String().Raw()
		secondClientSecret := second.Value("client_secret").String().Raw()
		secondRegistrationToken := second.Value("registration_access_token").String().Raw()

		require.NotEqual(t, firstClientID, secondClientID)
		require.NotEqual(t, firstClientSecret, secondClientSecret)
		require.NotEqual(t, firstRegistrationToken, secondRegistrationToken)

		firstClient, err := oauth.FindClient(testInstance, firstClientID)
		require.NoError(t, err)
		require.Equal(t, []string{"https://admin.example.com"}, firstClient.RedirectURIs)

		secondClient, err := oauth.FindClient(testInstance, secondClientID)
		require.NoError(t, err)
		require.Equal(t, []string{"https://workspace.sales.example.com"}, secondClient.RedirectURIs)
	})

	t.Run("RejectsInvalidToken", func(t *testing.T) {
		e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithHeader("Origin", "https://admin.example.com").
			WithJSON(map[string]string{
				"id_token": "not-a-token",
				"scope":    "io.cozy.files",
			}).
			Expect().
			Status(http.StatusBadRequest).
			JSON().Object().
			ValueEqual("error", "invalid token")
	})

	t.Run("RejectsAdminTokenWithoutSID", func(t *testing.T) {
		idToken := makeTokenExchangeSignedJWT(t, privateKey, kid, map[string]interface{}{
			"iss":        issuer,
			"aud":        []string{clientID},
			"sub":        "admin-user-without-sid",
			"iat":        time.Now().Unix(),
			"exp":        time.Now().Add(time.Hour).Unix(),
			"org_id":     testInstance.OrgID,
			"org_domain": testInstance.OrgDomain,
			"org_role":   "owner",
		})

		e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithHeader("Origin", "https://admin.example.com").
			WithJSON(map[string]string{
				"id_token": idToken,
				"scope":    "io.cozy.files",
			}).
			Expect().
			Status(http.StatusBadRequest).
			JSON().Object().
			ValueEqual("error", "sid claim is required")
	})

	t.Run("RejectsMissingAdminAuthorization", func(t *testing.T) {
		idToken := makeTokenExchangeSignedJWT(t, privateKey, kid, map[string]interface{}{
			"iss":        issuer,
			"aud":        []string{clientID},
			"sub":        "member-user",
			"sid":        "member-user-sid",
			"iat":        time.Now().Unix(),
			"exp":        time.Now().Add(time.Hour).Unix(),
			"org_id":     testInstance.OrgID,
			"org_domain": testInstance.OrgDomain,
		})

		e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithHeader("Origin", "https://admin.example.com").
			WithJSON(map[string]string{
				"id_token": idToken,
				"scope":    "io.cozy.files",
			}).
			Expect().
			Status(http.StatusBadRequest).
			JSON().Object().
			ValueEqual("error", "admin authorization is required")
	})

	t.Run("RejectsOrgIDMismatch", func(t *testing.T) {
		idToken := makeTokenExchangeSignedJWT(t, privateKey, kid, map[string]interface{}{
			"iss":        issuer,
			"aud":        []string{clientID},
			"sub":        "admin-user",
			"sid":        "admin-user-org-mismatch-sid",
			"iat":        time.Now().Unix(),
			"exp":        time.Now().Add(time.Hour).Unix(),
			"org_id":     "other-org",
			"org_domain": testInstance.OrgDomain,
			"org_role":   "owner",
		})

		e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithHeader("Origin", "https://admin.example.com").
			WithJSON(map[string]string{
				"id_token": idToken,
				"scope":    "io.cozy.files",
			}).
			Expect().
			Status(http.StatusBadRequest).
			JSON().Object().
			ValueEqual("error", "org_id mismatch")
	})

	t.Run("RejectsInvalidScope", func(t *testing.T) {
		idToken := makeTokenExchangeSignedJWT(t, privateKey, kid, map[string]interface{}{
			"iss":        issuer,
			"aud":        []string{clientID},
			"sub":        "admin-user",
			"sid":        "admin-user-invalid-scope-sid",
			"iat":        time.Now().Unix(),
			"exp":        time.Now().Add(time.Hour).Unix(),
			"org_id":     testInstance.OrgID,
			"org_domain": testInstance.OrgDomain,
			"org_role":   "owner",
		})

		e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithHeader("Origin", "https://admin.example.com").
			WithJSON(map[string]string{
				"id_token": idToken,
				"scope":    "io.cozy.unknown",
			}).
			Expect().
			Status(http.StatusBadRequest).
			JSON().Object().
			ValueEqual("error", `scope "io.cozy.unknown" is not allowed`)
	})

	// -----------------------------------------------------------------------
	// Session code minting via app token exchange tokens
	// -----------------------------------------------------------------------

	t.Run("AppTokenMintsSessionCode", func(t *testing.T) {
		const sid = "mail-app-sid-session-code-01"
		idToken := makeTokenExchangeSignedJWT(t, privateKey, kid, map[string]interface{}{
			"iss": issuer,
			"aud": []string{appTokenAudience},
			"sub": "mail-user",
			"sid": sid,
			"iat": time.Now().Unix(),
			"exp": time.Now().Add(time.Hour).Unix(),
		})

		resp := e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithHeader("Origin", "https://mail."+testInstance.Domain).
			WithJSON(map[string]string{
				"id_token":      idToken,
				"exchange_type": "app",
			}).
			Expect().
			Status(http.StatusOK)

		accessToken := resp.JSON().Object().Value("access_token").String().Raw()
		require.NotEmpty(t, accessToken)

		codeResp := e.POST("/auth/session_code").
			WithHost(testInstance.Domain).
			WithHeader("Authorization", "Bearer "+accessToken).
			Expect().
			Status(http.StatusCreated).
			JSON().Object()

		code := codeResp.Value("session_code").String().NotEmpty().Raw()
		require.NotEmpty(t, code)
		require.True(t, testInstance.CheckAndClearSessionCode(code))
		require.False(t, testInstance.CheckAndClearSessionCode(code))
	})

	t.Run("ForgedAppTokenCannotMintSessionCode", func(t *testing.T) {
		client := &oauth.Client{
			RedirectURIs: []string{"https://attacker.example/callback"},
			ClientName:   "forged-mail-client",
			SoftwareID:   appTokenSoftwareID,
		}
		require.Nil(t, client.Create(testInstance, oauth.SoftwareIDPrevalidated))

		claims := permission.Claims{
			RegisteredClaims: jwt.RegisteredClaims{
				Audience:  jwt.ClaimStrings{consts.AccessTokenAudience},
				ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
				IssuedAt:  jwt.NewNumericDate(time.Now()),
				Issuer:    testInstance.Domain,
				Subject:   client.ClientID,
			},
			Scope: oauth.BuildLinkedAppScope(appTokenAppSlug),
		}
		token := jwt.NewWithClaims(crypto.SigningMethod, claims)
		forgedAccessToken, err := token.SignedString([]byte("wrong-secret"))
		require.NoError(t, err)

		e.POST("/auth/session_code").
			WithHost(testInstance.Domain).
			WithHeader("Authorization", "Bearer "+forgedAccessToken).
			Expect().
			Status(http.StatusUnauthorized)
	})

	t.Run("AdminTokenCannotMintSessionCode", func(t *testing.T) {
		idToken := makeTokenExchangeSignedJWT(t, privateKey, kid, map[string]interface{}{
			"iss":        issuer,
			"aud":        []string{clientID},
			"sub":        "admin-user",
			"sid":        "admin-sid-session-code-02",
			"iat":        time.Now().Unix(),
			"exp":        time.Now().Add(time.Hour).Unix(),
			"org_id":     testInstance.OrgID,
			"org_domain": testInstance.OrgDomain,
			"org_role":   "owner",
		})

		resp := e.POST("/auth/token_exchange").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithHeader("Origin", "https://admin.example.com").
			WithJSON(map[string]string{
				"id_token": idToken,
				"scope":    "io.cozy.files",
			}).
			Expect().
			Status(http.StatusOK)

		accessToken := resp.JSON().Object().Value("access_token").String().Raw()
		require.NotEmpty(t, accessToken)

		e.POST("/auth/session_code").
			WithHost(testInstance.Domain).
			WithHeader("Authorization", "Bearer "+accessToken).
			Expect().
			Status(http.StatusUnauthorized)
	})

	t.Run("NoTokenCannotMintSessionCode", func(t *testing.T) {
		e.POST("/auth/session_code").
			WithHost(testInstance.Domain).
			Expect().
			Status(http.StatusUnauthorized)
	})

	t.Run("RegisteredLinkedAppClientCannotMintSessionCode", func(t *testing.T) {
		const redirectURI = "https://attacker.example/callback"
		reg := e.POST("/auth/register").
			WithHost(testInstance.Domain).
			WithHeader("Accept", "application/json").
			WithJSON(map[string]interface{}{
				"redirect_uris": []string{redirectURI},
				"client_name":   "registered-mail-client",
				"software_id":   appTokenSoftwareID,
			}).
			Expect().Status(http.StatusCreated).
			JSON().Object()
		regClientID := reg.Value("client_id").String().Raw()
		regClientSecret := reg.Value("client_secret").String().Raw()

		sess, err := session.New(testInstance, session.LongRun, "")
		require.NoError(t, err)
		cookie, err := sess.ToCookie()
		require.NoError(t, err)
		const csrf = "registered-linked-app-csrf"
		location := e.POST("/auth/authorize").
			WithHost(testInstance.Domain).
			WithFormField("state", "123456").
			WithFormField("client_id", regClientID).
			WithFormField("scope", "io.cozy.files").
			WithFormField("redirect_uri", redirectURI).
			WithFormField("response_type", "code").
			WithFormField("csrf_token", csrf).
			WithCookie("__Host-_csrf", csrf).
			WithCookie(cookie.Name, cookie.Value).
			WithRedirectPolicy(httpexpect.DontFollowRedirects).
			Expect().Status(http.StatusFound).
			Header("Location").Raw()
		u, err := url.Parse(location)
		require.NoError(t, err)

		tokens := e.POST("/auth/access_token").
			WithHost(testInstance.Domain).
			WithFormField("grant_type", "authorization_code").
			WithFormField("client_id", regClientID).
			WithFormField("client_secret", regClientSecret).
			WithFormField("code", u.Query().Get("code")).
			Expect().Status(http.StatusOK).
			JSON().Object()
		tokens.ValueEqual("scope", oauth.BuildLinkedAppScope(appTokenAppSlug))

		e.POST("/auth/session_code").
			WithHost(testInstance.Domain).
			WithHeader("Authorization", "Bearer "+tokens.Value("access_token").String().Raw()).
			Expect().
			Status(http.StatusUnauthorized)
	})

	t.Run("ReusesClientWithCurrentScopeAndOriginalCredentials", func(t *testing.T) {
		const sid = "reuse-admin-sid"
		first := exchange(t, sid, "admin", "io.cozy.files", "https://admin.example.com", http.StatusOK)
		id := first.Value("client_id").String().Raw()
		client, err := oauth.FindClient(testInstance, id)
		require.NoError(t, err)
		client.LastRefreshedAt = time.Now().Add(-time.Hour)
		require.NoError(t, couchdb.UpdateDoc(testInstance, client))
		revBefore := client.Rev()

		second := exchange(t, sid, "admin", "io.cozy.contacts", "https://admin.example.com", http.StatusOK)
		reused, err := oauth.FindClient(testInstance, id)
		require.NoError(t, err)
		require.Equal(t, revision.Generation(revBefore)+1, revision.Generation(reused.Rev()),
			"a reused client is written once per exchange")
		for _, field := range []string{"client_id", "client_secret", "registration_access_token"} {
			second.ValueEqual(field, first.Value(field).Raw())
		}
		assertValidToken(t, testInstance, first.Value("access_token").String().Raw(), consts.AccessTokenAudience, id, "io.cozy.files")
		assertValidToken(t, testInstance, second.Value("access_token").String().Raw(), consts.AccessTokenAudience, id, "io.cozy.contacts")
		assertValidToken(t, testInstance, second.Value("refresh_token").String().Raw(), consts.RefreshTokenAudience, id, "io.cozy.contacts")
		client, err = oauth.FindClient(testInstance, id)
		require.NoError(t, err)
		refreshed, err := time.Parse(time.RFC3339Nano, client.LastRefreshedAt.(string))
		require.NoError(t, err)
		require.WithinDuration(t, time.Now(), refreshed, time.Minute)
		refs, err := oidcbinding.ListOAuthClients(contextName, sid)
		require.NoError(t, err)
		require.Len(t, refs, 1)

		e.POST("/auth/access_token").WithHost(testInstance.Domain).
			WithForm(map[string]string{
				"grant_type": "refresh_token", "client_id": id,
				"client_secret": first.Value("client_secret").String().Raw(),
				"refresh_token": first.Value("refresh_token").String().Raw(),
			}).Expect().Status(http.StatusOK).JSON().Object().ValueEqual("scope", "io.cozy.files")
		e.DELETE("/auth/register/"+id).WithHost(testInstance.Domain).
			WithHeader("Authorization", "Bearer "+first.Value("registration_access_token").String().Raw()).
			Expect().Status(http.StatusNoContent)
		e.POST("/auth/access_token").WithHost(testInstance.Domain).
			WithForm(map[string]string{
				"grant_type": "refresh_token", "client_id": id,
				"client_secret": second.Value("client_secret").String().Raw(),
				"refresh_token": second.Value("refresh_token").String().Raw(),
			}).Expect().Status(http.StatusBadRequest)
	})

	t.Run("ReusesAppClientAndPreservesSessionIsolation", func(t *testing.T) {
		const sid = "reuse-app-sid"
		origin := "https://mail." + testInstance.Domain
		first := exchange(t, sid, "app", "", origin, http.StatusOK)
		second := exchange(t, sid, "app", "", origin, http.StatusOK)
		id := first.Value("client_id").String().Raw()
		second.ValueEqual("client_id", id)
		second.ValueEqual("client_secret", first.Value("client_secret").Raw())
		otherSession := exchange(t, "other-app-sid", "app", "", origin, http.StatusOK)
		require.NotEqual(t, id, otherSession.Value("client_id").String().Raw())
		admin := exchange(t, sid, "admin", "io.cozy.files", "https://admin.example.com", http.StatusOK)
		require.NotEqual(t, id, admin.Value("client_id").String().Raw())
		otherOrigin := exchange(t, sid, "admin", "io.cozy.files", "https://workspace.sales.example.com", http.StatusOK)
		for _, field := range []string{"client_id", "client_secret", "registration_access_token"} {
			otherOrigin.ValueEqual(field, admin.Value(field).Raw())
		}
		client, err := oauth.FindClient(testInstance, admin.Value("client_id").String().Raw())
		require.NoError(t, err)
		require.Equal(t, []string{"https://admin.example.com"}, client.RedirectURIs)

		deleted, err := oauth.DeleteByOIDCSession(contextName, sid)
		require.NoError(t, err)
		require.Equal(t, 2, deleted)
		_, err = oauth.FindClient(testInstance, id)
		require.True(t, couchdb.IsNotFoundError(err))
		_, err = oauth.FindClient(testInstance, otherSession.Value("client_id").String().Raw())
		require.NoError(t, err)
	})

	t.Run("ConcurrentExchangesCreateOneClient", func(t *testing.T) {
		const sid = "concurrent-exchange-sid"
		origins := []string{"https://admin.example.com", "https://workspace.sales.example.com"}
		ids := make([]string, 6)
		t.Run("Requests", func(t *testing.T) {
			for i := range ids {
				t.Run(fmt.Sprint(i), func(t *testing.T) {
					t.Parallel()
					response := exchange(t, sid, "admin", "io.cozy.files", origins[i%len(origins)], http.StatusOK)
					ids[i] = response.Value("client_id").String().Raw()
				})
			}
		})
		for _, id := range ids {
			require.NotEmpty(t, id)
			require.Equal(t, ids[0], id)
		}
		refs, err := oidcbinding.ListOAuthClients(contextName, sid)
		require.NoError(t, err)
		require.Len(t, refs, 1)
	})

	t.Run("DoesNotReuseUnrelatedOrStaleClients", func(t *testing.T) {
		for _, mismatch := range []string{"provider", "instance", "session", "software", "pending", "deleted", "missing-binding"} {
			t.Run(mismatch, func(t *testing.T) {
				sid := "mismatch-" + mismatch
				first := exchange(t, sid, "admin", "io.cozy.files", "https://admin.example.com", http.StatusOK)
				id := first.Value("client_id").String().Raw()
				client, err := oauth.FindClient(testInstance, id)
				require.NoError(t, err)
				switch mismatch {
				case "provider", "instance", "missing-binding":
					require.NoError(t, oidcbinding.UnbindOAuthClient(contextName, testInstance.Domain, sid, id))
					if mismatch == "provider" {
						require.NoError(t, oidcbinding.BindOAuthClient("other-provider", testInstance.Domain, sid, id))
					} else if mismatch == "instance" {
						require.NoError(t, oidcbinding.BindOAuthClient(contextName, "other.example.com", sid, id))
					}
				case "deleted":
					require.NoError(t, couchdb.DeleteDoc(testInstance, client))
				default:
					switch mismatch {
					case "session":
						client.OIDCSessionID = "other-session"
					case "software":
						client.SoftwareID = "other-software"
					case "pending":
						client.Pending = true
					}
					require.NoError(t, couchdb.UpdateDoc(testInstance, client))
				}
				second := exchange(t, sid, "admin", "io.cozy.files", "https://admin.example.com", http.StatusOK)
				require.NotEqual(t, id, second.Value("client_id").String().Raw())
				if mismatch != "deleted" {
					_, err = oauth.FindClient(testInstance, id)
					require.NoError(t, err)
				} else {
					refs, err := oidcbinding.ListOAuthClients(contextName, sid)
					require.NoError(t, err)
					require.Len(t, refs, 1)
				}
			})
		}
	})

	t.Run("ReusesOneExistingDuplicateWithoutDeletingOthers", func(t *testing.T) {
		const sid = "existing-duplicate-sid"
		first := exchange(t, sid, "admin", "io.cozy.files", "https://admin.example.com", http.StatusOK)
		duplicate, err := oauth.FindClient(testInstance, first.Value("client_id").String().Raw())
		require.NoError(t, err)
		require.Nil(t, duplicate.Create(testInstance, oauth.NotPending))
		require.NoError(t, oidcbinding.BindOAuthClient(contextName, testInstance.Domain, sid, duplicate.ClientID))
		refs, err := oidcbinding.ListOAuthClients(contextName, sid)
		require.NoError(t, err)
		require.Len(t, refs, 2)
		for range 2 {
			exchange(t, sid, "admin", "io.cozy.files", "https://admin.example.com", http.StatusOK).
				ValueEqual("client_id", refs[0].OAuthClientID)
		}
		for _, ref := range refs {
			_, err := oauth.FindClient(testInstance, ref.OAuthClientID)
			require.NoError(t, err)
		}
	})

	t.Run("RegeneratesMissingRegistrationTokenWithoutRegisteringAgain", func(t *testing.T) {
		const sid = "missing-registration-token-sid"
		first := exchange(t, sid, "admin", "io.cozy.files", "https://admin.example.com", http.StatusOK)
		id := first.Value("client_id").String().Raw()
		client, err := oauth.FindClient(testInstance, id)
		require.NoError(t, err)
		client.RegistrationToken = ""
		require.NoError(t, couchdb.UpdateDoc(testInstance, client))
		oldLimit := limits.GetMaximumLimit(limits.OAuthClientType)
		limits.SetMaximumLimit(limits.OAuthClientType, 0)
		t.Cleanup(func() { limits.SetMaximumLimit(limits.OAuthClientType, oldLimit) })
		second := exchange(t, sid, "admin", "io.cozy.files", "https://admin.example.com", http.StatusOK)
		second.ValueEqual("client_id", id)
		assertValidToken(t, testInstance, second.Value("registration_access_token").String().Raw(), consts.RegistrationTokenAudience, id, "")
	})

	t.Run("StorageFailuresDoNotDeleteReusedClientsOrCreateDuplicates", func(t *testing.T) {
		const sid = "reuse-storage-failure-sid"
		first := exchange(t, sid, "admin", "io.cozy.files", "https://admin.example.com", http.StatusOK)
		id := first.Value("client_id").String().Raw()
		before, _, err := oauth.GetAll(testInstance, 1000, "")
		require.NoError(t, err)
		stored, err := oauth.FindClient(testInstance, id)
		require.NoError(t, err)
		rev := stored.Rev()
		// A reused client is only written for last_refreshed_at: when that
		// write fails, the exchange still answers 200, as the refresh token
		// flow does.
		for method, status := range map[string]int{http.MethodGet: http.StatusServiceUnavailable, http.MethodPut: http.StatusOK} {
			t.Run(method, func(t *testing.T) {
				couchTransport.failMethod.Store(method)
				t.Cleanup(func() { couchTransport.failMethod.Store("") })
				res := exchange(t, sid, "admin", "io.cozy.files", "https://admin.example.com", status)
				if status == http.StatusOK {
					res.ValueEqual("client_id", id)
					res.ValueEqual("client_secret", first.Value("client_secret").Raw())
					assertValidToken(t, testInstance, res.Value("access_token").String().Raw(), consts.AccessTokenAudience, id, "io.cozy.files")
				}
			})
			client, err := oauth.FindClient(testInstance, id)
			require.NoError(t, err)
			require.Equal(t, rev, client.Rev(), "the exchange did not write the client")
			require.Equal(t, first.Value("client_secret").String().Raw(), client.ClientSecret)
			refs, err := oidcbinding.ListOAuthClients(contextName, sid)
			require.NoError(t, err)
			require.Len(t, refs, 1)
			after, _, err := oauth.GetAll(testInstance, 1000, "")
			require.NoError(t, err)
			require.Len(t, after, len(before))
		}
		exchange(t, sid, "admin", "io.cozy.files", "https://admin.example.com", http.StatusOK).ValueEqual("client_id", id)
		stored, err = oauth.FindClient(testInstance, id)
		require.NoError(t, err)
		require.Equal(t, revision.Generation(rev)+1, revision.Generation(stored.Rev()), "the next exchange writes the client once")
	})

	t.Run("ConflictOnLastWriteFailsReusedExchange", func(t *testing.T) {
		const sid = "reuse-deleted-client-sid"
		exchange(t, sid, "admin", "io.cozy.files", "https://admin.example.com", http.StatusOK)
		// Only a back-channel logout writes the client without its lock: it
		// deleted the client between the re-read and the last write.
		couchTransport.conflictPut.Store(true)
		t.Cleanup(func() { couchTransport.conflictPut.Store(false) })
		exchange(t, sid, "admin", "io.cozy.files", "https://admin.example.com", http.StatusConflict)
	})

	t.Run("FailedBindingDeletesOnlyNewClient", func(t *testing.T) {
		before, _, err := oauth.GetAll(testInstance, 1000, "")
		require.NoError(t, err)
		couchTransport.failMethod.Store(http.MethodPut)
		t.Cleanup(func() { couchTransport.failMethod.Store("") })
		exchange(t, "new-client-binding-failure", "admin", "io.cozy.files", "https://admin.example.com", http.StatusServiceUnavailable)
		couchTransport.failMethod.Store("")
		after, _, err := oauth.GetAll(testInstance, 1000, "")
		require.NoError(t, err)
		require.Len(t, after, len(before))
	})
}

type tokenExchangeCouchDBTransport struct {
	http.RoundTripper
	failMethod  atomic.Value
	conflictPut atomic.Bool
}

func (transport *tokenExchangeCouchDBTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !strings.Contains(req.URL.Path, couchdb.EscapeCouchdbName(consts.OAuthClients)+"/") {
		return transport.RoundTripper.RoundTrip(req)
	}
	if req.Method == transport.failMethod.Load() {
		return nil, fmt.Errorf("simulated OAuth client storage failure")
	}
	if req.Method == http.MethodPut && transport.conflictPut.Load() {
		return &http.Response{
			StatusCode: http.StatusConflict,
			Header:     http.Header{"Content-Type": {"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":"conflict","reason":"Document update conflict."}`)),
			Request:    req,
		}, nil
	}
	return transport.RoundTripper.RoundTrip(req)
}

func getLoginCSRFToken(e *httpexpect.Expect) string {
	return e.GET("/auth/login").
		WithHost(domain).
		Expect().Status(200).
		Cookie("__Host-_csrf").Value().Raw()
}

func getConfirmCSRFToken(e *httpexpect.Expect) string {
	return e.GET("/auth/confirm").
		WithQuery("state", "123").
		WithHost(domain).
		Expect().Status(200).
		Cookie("__Host-_csrf").Value().Raw()
}

func fakeAPI(g *echo.Group) {
	g.Use(middlewares.NeedInstance, middlewares.LoadSession)
	g.GET("", func(c echo.Context) error {
		var content string
		if middlewares.IsLoggedIn(c) {
			content = "logged_in"
		} else {
			content = "who_are_you"
		}
		return c.String(http.StatusOK, content)
	})
}

func assertValidToken(t *testing.T, testInstance *instance.Instance, token, audience, subject, scope string) {
	claims := permission.Claims{}
	err := crypto.ParseJWT(token, func(token *jwt.Token) (interface{}, error) {
		return testInstance.OAuthSecret, nil
	}, &claims)
	assert.NoError(t, err)
	assert.Equal(t, audience, claims.Audience[0])
	assert.Equal(t, testInstance.Domain, claims.Issuer)
	assert.Equal(t, subject, claims.Subject)
	assert.Equal(t, scope, claims.Scope)
}

func newTokenExchangeSigningKey(t *testing.T) (*rsa.PrivateKey, string, string) {
	t.Helper()

	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	kid := "token-exchange-test-key"
	jwksServer := newTokenExchangeJWKSHandler(t, privateKey, kid)
	t.Cleanup(jwksServer.Close)

	return privateKey, kid, jwksServer.URL + "/jwks"
}

func makeTokenExchangeOIDCConfig(issuer, clientID, jwksURL string) map[string]interface{} {
	return map[string]interface{}{
		"allow_oauth_token":       true,
		"issuer":                  issuer,
		"client_id":               clientID,
		"client_secret":           "provider-secret",
		"scope":                   "openid profile email ADMIN",
		"redirect_uri":            "https://admin.example.com/callback",
		"authorize_url":           "https://sign-up.example.com/authorize",
		"token_url":               "https://sign-up.example.com/token",
		"userinfo_url":            "https://sign-up.example.com/userinfo",
		"userinfo_instance_field": "workplaceFqdn",
		"id_token_jwk_url":        jwksURL,
	}
}

func makeTokenExchangeAppManifest(slug, clientURLFlag string) []byte {
	var flagField string
	if clientURLFlag != "" {
		flagField = fmt.Sprintf(`, "client_url_flag": %q`, clientURLFlag)
	}
	return []byte(fmt.Sprintf(`{
  "name": "Mail",
  "name_prefix": "Twake",
  "slug": %q,
  "source": "registry://%s",
  "version": "1.0.0",
  "type": "webapp",
  "routes": {
    "/": {
      "folder": "/",
      "index": "index.html",
      "public": false
    }
  },
  "permissions": {
    "contacts": {
      "description": "Required to display the avatar",
      "type": "io.cozy.contacts",
      "verbs": ["GET"]
    }
  }%s
}`, slug, slug, flagField))
}

func installTokenExchangeWebapp(t *testing.T, inst *instance.Instance, manifestJSON []byte) {
	t.Helper()

	var manifest app.WebappManifest
	require.NoError(t, json.Unmarshal(manifestJSON, &manifest))
	require.NoError(t, manifest.Create(inst))
}

func newTokenExchangeRegistry(t *testing.T, slug string, manifestJSON []byte) *httptest.Server {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/registry/" + slug, "/registry/" + slug + "/":
			_, _ = fmt.Fprintf(w, `{"slug":%q,"type":"webapp"}`, slug)
		case "/registry/" + slug + "/stable/latest":
			version := map[string]interface{}{
				"slug":       slug,
				"version":    "1.0.0",
				"url":        "https://example.com/" + slug + ".tar.gz",
				"sha256":     "00",
				"created_at": time.Now().Format(time.RFC3339),
				"size":       "0",
				"manifest":   json.RawMessage(manifestJSON),
			}
			if err := json.NewEncoder(w).Encode(version); err != nil {
				w.WriteHeader(http.StatusInternalServerError)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func makeTokenExchangeSignedJWT(t *testing.T, privateKey *rsa.PrivateKey, kid string, claims map[string]interface{}) string {
	t.Helper()

	token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims(claims))
	token.Header["kid"] = kid
	signed, err := token.SignedString(privateKey)
	require.NoError(t, err)
	return signed
}

func newTokenExchangeJWKSHandler(t *testing.T, privateKey *rsa.PrivateKey, kid string) *httptest.Server {
	t.Helper()

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/jwks" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		e := big.NewInt(int64(privateKey.PublicKey.E)).Bytes()
		payload := map[string]interface{}{
			"keys": []map[string]string{{
				"kty": "RSA",
				"use": "sig",
				"kid": kid,
				"alg": "RS256",
				"n":   base64.RawURLEncoding.EncodeToString(privateKey.PublicKey.N.Bytes()),
				"e":   base64.RawURLEncoding.EncodeToString(e),
			}},
		}
		require.NoError(t, json.NewEncoder(w).Encode(payload))
	}))
}
