package settings_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/appaccount"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	ldapRestServiceID = "cozy-stack"
	ldapRestSecret    = "a-secret-of-at-least-32-characters"
)

type ldapRestCall struct {
	Method string
	Path   string
	Body   string
}

// fakeLDAPRest checks the HMAC signature as the core/auth/hmac plugin of
// LDAP-REST does, records the calls and answers with status and body.
func fakeLDAPRest(t *testing.T, status int, body string) (*httptest.Server, *[]ldapRestCall) {
	t.Helper()
	calls := []ldapRestCall{}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqBody, _ := io.ReadAll(r.Body)
		if !hasValidSignature(r, reqBody) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		calls = append(calls, ldapRestCall{Method: r.Method, Path: r.URL.RequestURI(), Body: string(reqBody)})
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(ts.Close)
	return ts, &calls
}

func hasValidSignature(r *http.Request, body []byte) bool {
	credentials, ok := strings.CutPrefix(r.Header.Get("Authorization"), "HMAC-SHA256 ")
	if !ok {
		return false
	}
	parts := strings.Split(credentials, ":")
	if len(parts) != 3 {
		return false
	}
	serviceID, timestamp, signature := parts[0], parts[1], parts[2]
	// LDAP-REST reads the timestamp in milliseconds and refuses it 5 minutes
	// away from its clock.
	millis, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil || time.Since(time.UnixMilli(millis)).Abs() > 5*time.Minute {
		return false
	}
	bodyHash := ""
	if len(body) > 0 {
		sum := sha256.Sum256(body)
		bodyHash = hex.EncodeToString(sum[:])
	}
	mac := hmac.New(sha256.New, []byte(ldapRestSecret))
	fmt.Fprintf(mac, "%s|%s|%s|%s", r.Method, r.URL.RequestURI(), timestamp, bodyHash)
	return serviceID == ldapRestServiceID && hex.EncodeToString(mac.Sum(nil)) == signature
}

func newAppAccountsInstance(flags map[string]interface{}) *instance.Instance {
	return &instance.Instance{
		Domain:       "alice.example.net",
		Email:        "alice@example.com",
		ContextName:  "test-context",
		FeatureFlags: flags,
	}
}

func setupAppAccounts(t *testing.T, ldapRestURL string, inst *instance.Instance, pdoc *permission.Permission) string {
	t.Helper()
	config.GetConfig().AppAccounts = map[string]config.AppAccounts{
		"test-context": {URL: ldapRestURL, ServiceID: ldapRestServiceID, Secret: ldapRestSecret},
	}
	t.Cleanup(func() { config.GetConfig().AppAccounts = nil })
	return setupForceDeletionRouter(t, inst, pdoc, &spyRabbitMQ{}).URL
}

// useFlagManager makes the Manager of test-context answer the flag with the
// value that flag holds ("true" or "false"), or with a 503 for "unavailable".
func useFlagManager(t *testing.T, flag *atomic.Value) {
	t.Helper()
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		value := flag.Load().(string)
		if value == "unavailable" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintf(w, `{"flags":{"settings.applicative-accounts.enabled":%s}}`, value)
	}))
	t.Cleanup(manager.Close)
	conf := config.GetConfig()
	oldClouderies := conf.Clouderies
	conf.Clouderies = map[string]config.ClouderyConfig{
		"test-context": {API: config.ClouderyAPI{URL: manager.URL, Token: "fixture"}},
	}
	t.Cleanup(func() { conf.Clouderies = oldClouderies })
}

func TestAppAccounts(t *testing.T) {
	config.UseTestFile(t)
	enabled := map[string]interface{}{"settings.applicative-accounts.enabled": true}

	t.Run("RejectNonSettingsApp", func(t *testing.T) {
		ldapRest, calls := fakeLDAPRest(t, http.StatusOK, `[]`)
		oauthPerm := &permission.Permission{Type: permission.TypeOauth, SourceID: "some-oauth-client"}
		e := testutils.CreateTestClient(t, setupAppAccounts(t, ldapRest.URL, newAppAccountsInstance(enabled), oauthPerm))

		e.GET("/settings/app-accounts").Expect().Status(http.StatusForbidden)
		assert.Empty(t, *calls)
	})

	t.Run("RejectOtherWebapps", func(t *testing.T) {
		ldapRest, calls := fakeLDAPRest(t, http.StatusOK, `[]`)
		drivePerm := &permission.Permission{Type: permission.TypeWebapp, SourceID: consts.Apps + "/drive"}
		e := testutils.CreateTestClient(t, setupAppAccounts(t, ldapRest.URL, newAppAccountsInstance(enabled), drivePerm))

		e.GET("/settings/app-accounts").Expect().Status(http.StatusForbidden)
		e.POST("/settings/app-accounts").WithJSON(map[string]string{"name": "Phone"}).
			Expect().Status(http.StatusForbidden)
		e.DELETE("/settings/app-accounts/alice_c12345678").Expect().Status(http.StatusForbidden)
		assert.Empty(t, *calls)
	})

	t.Run("RejectABlockedInstance", func(t *testing.T) {
		ldapRest, calls := fakeLDAPRest(t, http.StatusOK, `[]`)
		inst := newAppAccountsInstance(enabled)
		inst.Blocked = true
		inst.BlockingReason = instance.BlockedPaymentFailed.Code
		e := testutils.CreateTestClient(t, setupAppAccounts(t, ldapRest.URL, inst, settingsAppPermission()))

		e.GET("/settings/app-accounts").Expect().Status(http.StatusPaymentRequired)
		e.POST("/settings/app-accounts").WithJSON(map[string]string{"name": "Phone"}).
			Expect().Status(http.StatusPaymentRequired)
		e.DELETE("/settings/app-accounts/alice_c12345678").Expect().Status(http.StatusPaymentRequired)
		assert.Empty(t, *calls)
	})

	t.Run("RejectWithoutFlag", func(t *testing.T) {
		ldapRest, calls := fakeLDAPRest(t, http.StatusOK, `[]`)
		disabled := map[string]interface{}{"settings.applicative-accounts.enabled": false}
		e := testutils.CreateTestClient(t, setupAppAccounts(t, ldapRest.URL, newAppAccountsInstance(disabled), settingsAppPermission()))

		e.GET("/settings/app-accounts").Expect().Status(http.StatusForbidden)
		e.POST("/settings/app-accounts").WithJSON(map[string]string{"name": "Phone"}).
			Expect().Status(http.StatusForbidden)
		e.DELETE("/settings/app-accounts/alice_c12345678").Expect().Status(http.StatusForbidden)
		assert.Empty(t, *calls)
	})

	t.Run("ListForwardsTheAccountsOfTheOwner", func(t *testing.T) {
		ldapRest, calls := fakeLDAPRest(t, http.StatusOK, `[{"uid":"alice_c12345678","name":"Phone"}]`)
		e := testutils.CreateTestClient(t, setupAppAccounts(t, ldapRest.URL, newAppAccountsInstance(enabled), settingsAppPermission()))

		e.GET("/settings/app-accounts").Expect().Status(http.StatusOK).
			JSON().Array().Value(0).Object().HasValue("uid", "alice_c12345678")
		require.Len(t, *calls, 1)
		assert.Equal(t, ldapRestCall{Method: "GET", Path: "/api/v1/users/alice@example.com/app-accounts"}, (*calls)[0])
	})

	t.Run("CreateSendsOnlyTheName", func(t *testing.T) {
		ldapRest, calls := fakeLDAPRest(t, http.StatusOK, `{"uid":"alice_c12345678","pwd":"secret","mail":"alice@example.com"}`)
		e := testutils.CreateTestClient(t, setupAppAccounts(t, ldapRest.URL, newAppAccountsInstance(enabled), settingsAppPermission()))

		e.POST("/settings/app-accounts").
			WithJSON(map[string]string{"name": "  Phone ", "mail": "bob@example.com"}).
			Expect().Status(http.StatusOK).
			JSON().Object().HasValue("pwd", "secret")
		require.Len(t, *calls, 1)
		assert.Equal(t, ldapRestCall{
			Method: "POST",
			Path:   "/api/v1/users/alice@example.com/app-accounts",
			Body:   `{"name":"Phone"}`,
		}, (*calls)[0])
	})

	t.Run("CreateRequiresAName", func(t *testing.T) {
		ldapRest, calls := fakeLDAPRest(t, http.StatusOK, `{}`)
		e := testutils.CreateTestClient(t, setupAppAccounts(t, ldapRest.URL, newAppAccountsInstance(enabled), settingsAppPermission()))

		e.POST("/settings/app-accounts").WithJSON(map[string]string{"name": " "}).
			Expect().Status(http.StatusUnprocessableEntity)
		assert.Empty(t, *calls)
	})

	t.Run("DeleteEscapesTheUID", func(t *testing.T) {
		ldapRest, calls := fakeLDAPRest(t, http.StatusOK, `{"uid":"alice_c12345678"}`)
		e := testutils.CreateTestClient(t, setupAppAccounts(t, ldapRest.URL, newAppAccountsInstance(enabled), settingsAppPermission()))

		e.DELETE("/settings/app-accounts/{uid}").WithPath("uid", "alice_c1/../bob").
			Expect().Status(http.StatusOK)
		require.Len(t, *calls, 1)
		assert.Equal(t, "/api/v1/users/alice@example.com/app-accounts/alice_c1%2F..%2Fbob", (*calls)[0].Path)
	})

	t.Run("DeleteUnescapesTheUID", func(t *testing.T) {
		ldapRest, calls := fakeLDAPRest(t, http.StatusOK, `{"uid":"alice@example.com_c1"}`)
		url := setupAppAccounts(t, ldapRest.URL, newAppAccountsInstance(enabled), settingsAppPermission())

		req, err := http.NewRequest(http.MethodDelete, url+"/settings/app-accounts/alice%40example.com_c1", nil)
		require.NoError(t, err)
		res, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer res.Body.Close()
		assert.Equal(t, http.StatusOK, res.StatusCode)
		require.Len(t, *calls, 1)
		assert.Equal(t, "/api/v1/users/alice@example.com/app-accounts/alice@example.com_c1", (*calls)[0].Path)
	})

	t.Run("DeleteRejectsADotSegment", func(t *testing.T) {
		ldapRest, calls := fakeLDAPRest(t, http.StatusOK, `{}`)
		url := setupAppAccounts(t, ldapRest.URL, newAppAccountsInstance(enabled), settingsAppPermission())

		for _, uid := range []string{"%2E", "%2E%2E"} {
			req, err := http.NewRequest(http.MethodDelete, url+"/settings/app-accounts/"+uid, nil)
			require.NoError(t, err)
			res, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			res.Body.Close()
			assert.Equal(t, http.StatusUnprocessableEntity, res.StatusCode, uid)
		}
		assert.Empty(t, *calls)
	})

	t.Run("ForwardsAClientError", func(t *testing.T) {
		ldapRest, _ := fakeLDAPRest(t, http.StatusForbidden, `{"error":"UID does not belong to user"}`)
		e := testutils.CreateTestClient(t, setupAppAccounts(t, ldapRest.URL, newAppAccountsInstance(enabled), settingsAppPermission()))

		e.DELETE("/settings/app-accounts/bob_c12345678").Expect().Status(http.StatusForbidden).
			JSON().Object().HasValue("error", "UID does not belong to user")
	})

	t.Run("AnswersBadGatewayWhenLDAPRestRefusesTheStack", func(t *testing.T) {
		ldapRest, _ := fakeLDAPRest(t, http.StatusOK, `[]`)
		url := setupAppAccounts(t, ldapRest.URL, newAppAccountsInstance(enabled), settingsAppPermission())
		config.GetConfig().AppAccounts["test-context"] = config.AppAccounts{
			URL: ldapRest.URL, ServiceID: ldapRestServiceID, Secret: "a-wrong-secret",
		}
		e := testutils.CreateTestClient(t, url)

		e.GET("/settings/app-accounts").Expect().Status(http.StatusBadGateway)
	})

	t.Run("CreateReadsTheFlagWithoutTheManagerCache", func(t *testing.T) {
		ldapRest, calls := fakeLDAPRest(t, http.StatusOK, `[]`)
		var flag atomic.Value
		flag.Store("true")
		useFlagManager(t, &flag)
		inst := newAppAccountsInstance(nil)
		inst.FeatureSets = []string{"app-accounts-fresh-flag"}
		e := testutils.CreateTestClient(t, setupAppAccounts(t, ldapRest.URL, inst, settingsAppPermission()))
		e.GET("/settings/app-accounts").Expect().Status(http.StatusOK)

		flag.Store("false")
		e.GET("/settings/app-accounts").Expect().Status(http.StatusOK)
		e.POST("/settings/app-accounts").WithJSON(map[string]string{"name": "Phone"}).
			Expect().Status(http.StatusForbidden)

		flag.Store("unavailable")
		e.POST("/settings/app-accounts").WithJSON(map[string]string{"name": "Phone"}).
			Expect().Status(http.StatusForbidden)
		assert.Len(t, *calls, 2, "only the two listings reach LDAP-REST")
	})

	t.Run("DenyWhenTheManagerFails", func(t *testing.T) {
		ldapRest, calls := fakeLDAPRest(t, http.StatusOK, `[]`)
		var flag atomic.Value
		flag.Store("unavailable")
		useFlagManager(t, &flag)
		conf := config.GetConfig()
		oldContexts := conf.Contexts
		conf.Contexts = map[string]interface{}{
			"test-context": map[string]interface{}{"features": enabled},
		}
		t.Cleanup(func() { conf.Contexts = oldContexts })
		inst := newAppAccountsInstance(nil)
		inst.FeatureSets = []string{"app-accounts-manager-down"}
		e := testutils.CreateTestClient(t, setupAppAccounts(t, ldapRest.URL, inst, settingsAppPermission()))

		e.GET("/settings/app-accounts").Expect().Status(http.StatusForbidden)
		e.DELETE("/settings/app-accounts/alice_c12345678").Expect().Status(http.StatusForbidden)
		assert.Empty(t, *calls)
	})

	t.Run("ReturnsARedirectAsIs", func(t *testing.T) {
		var redirected atomic.Bool
		target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			redirected.Store(true)
		}))
		t.Cleanup(target.Close)
		ldapRest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", target.URL)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusFound)
			_, _ = io.WriteString(w, `{"moved":true}`)
		}))
		t.Cleanup(ldapRest.Close)
		url := setupAppAccounts(t, ldapRest.URL, newAppAccountsInstance(enabled), settingsAppPermission())

		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}
		res, err := client.Post(url+"/settings/app-accounts", "application/json", strings.NewReader(`{"name":"Phone"}`))
		require.NoError(t, err)
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		assert.Equal(t, http.StatusFound, res.StatusCode)
		assert.JSONEq(t, `{"moved":true}`, string(body))
		assert.False(t, redirected.Load())
	})

	t.Run("RejectAnOversizedCreation", func(t *testing.T) {
		ldapRest, calls := fakeLDAPRest(t, http.StatusOK, `{}`)
		e := testutils.CreateTestClient(t, setupAppAccounts(t, ldapRest.URL, newAppAccountsInstance(enabled), settingsAppPermission()))

		e.POST("/settings/app-accounts").WithJSON(map[string]string{"name": strings.Repeat("a", 5<<10)}).
			Expect().Status(http.StatusRequestEntityTooLarge)
		assert.Empty(t, *calls)
	})

	t.Run("AnswersBadGatewayOnAnOversizedResponse", func(t *testing.T) {
		ldapRest, _ := fakeLDAPRest(t, http.StatusOK, `["`+strings.Repeat("a", 1<<20)+`"]`)
		url := setupAppAccounts(t, ldapRest.URL, newAppAccountsInstance(enabled), settingsAppPermission())

		res, err := http.Get(url + "/settings/app-accounts")
		require.NoError(t, err)
		defer res.Body.Close()
		_, _ = io.Copy(io.Discard, res.Body)
		assert.Equal(t, http.StatusBadGateway, res.StatusCode)
	})

	t.Run("AnswersBadGatewayWhenLDAPRestFails", func(t *testing.T) {
		ldapRest, _ := fakeLDAPRest(t, http.StatusInternalServerError, `{"error":"internal directory detail"}`)
		e := testutils.CreateTestClient(t, setupAppAccounts(t, ldapRest.URL, newAppAccountsInstance(enabled), settingsAppPermission()))

		e.GET("/settings/app-accounts").Expect().Status(http.StatusBadGateway).
			Body().NotContains("internal directory detail")
	})

	t.Run("AnswersBadGatewayWhenLDAPRestIsUnreachable", func(t *testing.T) {
		e := testutils.CreateTestClient(t, setupAppAccounts(t, "http://127.0.0.1:9", newAppAccountsInstance(enabled), settingsAppPermission()))

		e.GET("/settings/app-accounts").Expect().Status(http.StatusBadGateway)
	})

	t.Run("AnswersNotFoundWithoutEmail", func(t *testing.T) {
		ldapRest, calls := fakeLDAPRest(t, http.StatusOK, `[]`)
		inst := newAppAccountsInstance(enabled)
		inst.Email = ""
		e := testutils.CreateTestClient(t, setupAppAccounts(t, ldapRest.URL, inst, settingsAppPermission()))

		e.GET("/settings/app-accounts").Expect().Status(http.StatusNotFound)
		assert.Empty(t, *calls)
	})

	t.Run("AnswersNotFoundWithoutConfiguration", func(t *testing.T) {
		url := setupAppAccounts(t, "", newAppAccountsInstance(enabled), settingsAppPermission())
		e := testutils.CreateTestClient(t, url)

		e.GET("/settings/app-accounts").Expect().Status(http.StatusNotFound)
	})
}

// mobileConfigPath returns the path of a valid profile link for inst.
func mobileConfigPath(t *testing.T, inst *instance.Instance) string {
	t.Helper()
	creds := appaccount.Credentials{UID: "alice_c12345678", Name: "iPhone", Password: "AbC3@-2xYz!"}
	token, _, err := appaccount.NewMobileConfigToken(inst, creds)
	require.NoError(t, err)
	return "/settings/app-accounts/mobileconfig/" + token
}

func TestAppAccountsMobileConfig(t *testing.T) {
	config.UseTestFile(t)
	flags := map[string]interface{}{
		"settings.applicative-accounts.enabled": true,
		"settings.applicative-accounts.servers": map[string]interface{}{
			"caldav": map[string]interface{}{"url": "https://dav.example.com/calendars/"},
		},
	}
	creds := map[string]string{"uid": "alice_c12345678", "name": "iPhone", "password": "AbC3@-2xYz!"}

	t.Run("RejectOtherWebapps", func(t *testing.T) {
		drivePerm := &permission.Permission{Type: permission.TypeWebapp, SourceID: consts.Apps + "/drive"}
		e := testutils.CreateTestClient(t, setupAppAccounts(t, "", newAppAccountsInstance(flags), drivePerm))

		e.POST("/settings/app-accounts/mobileconfig").WithJSON(creds).Expect().Status(http.StatusForbidden)
	})

	t.Run("RejectABlockedInstance", func(t *testing.T) {
		inst := newAppAccountsInstance(flags)
		inst.Blocked = true
		inst.BlockingReason = instance.BlockedPaymentFailed.Code
		e := testutils.CreateTestClient(t, setupAppAccounts(t, "", inst, settingsAppPermission()))

		e.POST("/settings/app-accounts/mobileconfig").WithJSON(creds).Expect().Status(http.StatusPaymentRequired)
		e.GET(mobileConfigPath(t, inst)).Expect().Status(http.StatusPaymentRequired)
	})

	t.Run("RejectWithoutFlag", func(t *testing.T) {
		disabled := map[string]interface{}{"settings.applicative-accounts.enabled": false}
		inst := newAppAccountsInstance(disabled)
		path := mobileConfigPath(t, inst)
		e := testutils.CreateTestClient(t, setupAppAccounts(t, "", inst, settingsAppPermission()))

		e.POST("/settings/app-accounts/mobileconfig").WithJSON(creds).Expect().Status(http.StatusForbidden)
		e.GET(path).Expect().Status(http.StatusNotFound)

		enabled := testutils.CreateTestClient(t, setupAppAccounts(t, "", newAppAccountsInstance(flags), nil))
		enabled.GET(path).Expect().Status(http.StatusOK)
	})

	t.Run("DenyWhenTheManagerFails", func(t *testing.T) {
		var flag atomic.Value
		flag.Store("unavailable")
		useFlagManager(t, &flag)
		conf := config.GetConfig()
		oldContexts := conf.Contexts
		conf.Contexts = map[string]interface{}{
			"test-context": map[string]interface{}{"features": flags},
		}
		t.Cleanup(func() { conf.Contexts = oldContexts })
		inst := newAppAccountsInstance(nil)
		inst.FeatureSets = []string{"app-accounts-mobileconfig-manager-down"}
		e := testutils.CreateTestClient(t, setupAppAccounts(t, "", inst, nil))

		e.GET(mobileConfigPath(t, inst)).Expect().Status(http.StatusNotFound)
	})

	t.Run("AnswersNotFoundWithoutConfiguration", func(t *testing.T) {
		inst := newAppAccountsInstance(flags)
		e := testutils.CreateTestClient(t, setupAppAccounts(t, "", inst, settingsAppPermission()))
		config.GetConfig().AppAccounts = nil

		e.POST("/settings/app-accounts/mobileconfig").WithJSON(creds).Expect().Status(http.StatusNotFound)
		e.GET(mobileConfigPath(t, inst)).Expect().Status(http.StatusNotFound)
	})

	t.Run("AnswersNotFoundWithoutEmail", func(t *testing.T) {
		inst := newAppAccountsInstance(flags)
		inst.Email = ""
		e := testutils.CreateTestClient(t, setupAppAccounts(t, "", inst, settingsAppPermission()))

		e.POST("/settings/app-accounts/mobileconfig").WithJSON(creds).Expect().Status(http.StatusNotFound)
	})

	t.Run("RejectAnOversizedRequest", func(t *testing.T) {
		e := testutils.CreateTestClient(t, setupAppAccounts(t, "", newAppAccountsInstance(flags), settingsAppPermission()))

		e.POST("/settings/app-accounts/mobileconfig").
			WithJSON(map[string]string{"uid": "alice_c12345678", "name": strings.Repeat("a", 5<<10), "password": "x"}).
			Expect().Status(http.StatusRequestEntityTooLarge)
	})

	t.Run("RejectAnUnusableServer", func(t *testing.T) {
		noScheme := map[string]interface{}{
			"settings.applicative-accounts.enabled": true,
			"settings.applicative-accounts.servers": map[string]interface{}{
				"caldav": map[string]interface{}{"url": "dav.example.com/calendars/"},
			},
		}
		e := testutils.CreateTestClient(t, setupAppAccounts(t, "", newAppAccountsInstance(noScheme), settingsAppPermission()))

		e.POST("/settings/app-accounts/mobileconfig").WithJSON(creds).Expect().Status(http.StatusInternalServerError)
	})

	t.Run("RejectWithoutServerToSetUp", func(t *testing.T) {
		imapOnly := map[string]interface{}{
			"settings.applicative-accounts.enabled": true,
			"settings.applicative-accounts.servers": map[string]interface{}{
				"imap": map[string]interface{}{"host": "imap.example.com", "port": 993, "security": "SSL/TLS"},
			},
		}
		e := testutils.CreateTestClient(t, setupAppAccounts(t, "", newAppAccountsInstance(imapOnly), settingsAppPermission()))

		e.POST("/settings/app-accounts/mobileconfig").WithJSON(creds).Expect().Status(http.StatusNotFound)
	})

	t.Run("RequiresThePassword", func(t *testing.T) {
		e := testutils.CreateTestClient(t, setupAppAccounts(t, "", newAppAccountsInstance(flags), settingsAppPermission()))

		e.POST("/settings/app-accounts/mobileconfig").
			WithJSON(map[string]string{"uid": "alice_c12345678", "name": "iPhone"}).
			Expect().Status(http.StatusUnprocessableEntity)
	})

	t.Run("ServesTheProfileOfTheLink", func(t *testing.T) {
		settings := testutils.CreateTestClient(t, setupAppAccounts(t, "", newAppAccountsInstance(flags), settingsAppPermission()))

		link := settings.POST("/settings/app-accounts/mobileconfig").WithJSON(creds).
			Expect().Status(http.StatusOK).JSON().Object()
		link.Value("expires_at").String().AsDateTime(time.RFC3339).
			InRange(time.Now().Add(7*time.Minute), time.Now().Add(9*time.Minute))
		linkURL, err := url.Parse(link.Value("url").String().Raw())
		require.NoError(t, err)
		assert.Equal(t, "alice.example.net", linkURL.Host)

		phone := testutils.CreateTestClient(t, setupAppAccounts(t, "", newAppAccountsInstance(flags), nil))
		res := phone.GET(linkURL.Path).Expect().Status(http.StatusOK)
		res.Header("Content-Type").IsEqual("application/x-apple-aspen-config")
		res.Header("Content-Disposition").HasPrefix("attachment")
		res.Header("Cache-Control").IsEqual("no-store")
		body := res.Body().Raw()
		assert.Contains(t, body, "<string>com.apple.caldav.account</string>")
		assert.NotContains(t, body, "com.apple.mail.managed")
		assert.Contains(t, body, "<key>CalDAVPassword</key><string>AbC3@-2xYz!</string>")
	})

	t.Run("RejectAnInvalidToken", func(t *testing.T) {
		e := testutils.CreateTestClient(t, setupAppAccounts(t, "", newAppAccountsInstance(flags), settingsAppPermission()))

		e.GET("/settings/app-accounts/mobileconfig/not-a-token").Expect().Status(http.StatusNotFound)
	})
}
