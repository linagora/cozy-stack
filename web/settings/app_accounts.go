package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/appaccount"
	"github.com/cozy/cozy-stack/model/feature"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/jsonapi"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/labstack/echo/v4"
)

const appAccountsFlag = "settings.applicative-accounts.enabled"

// maxAppAccountBody bounds the request bodies, which carry a name, or a uid, a
// name and a password.
const maxAppAccountBody = 4 << 10

func (h *HTTPHandler) listAppAccounts(c echo.Context) error {
	inst, err := allowAppAccounts(c, feature.EnabledStrict)
	if err != nil {
		return err
	}
	res, err := appaccount.List(inst)
	return forwardAppAccounts(c, inst, res, err)
}

func (h *HTTPHandler) createAppAccount(c echo.Context) error {
	// The creation skips the cache of the manager flags, so that a user who
	// just lost the feature cannot add an account.
	inst, err := allowAppAccounts(c, feature.EnabledFresh)
	if err != nil {
		return err
	}
	var body struct {
		Name string `json:"name"`
	}
	if err := decodeAppAccountBody(c, &body); err != nil {
		return err
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		return jsonapi.InvalidAttribute("name", errors.New("the name is required"))
	}
	res, err := appaccount.Create(inst, name)
	return forwardAppAccounts(c, inst, res, err)
}

func (h *HTTPHandler) deleteAppAccount(c echo.Context) error {
	inst, err := allowAppAccounts(c, feature.EnabledStrict)
	if err != nil {
		return err
	}
	uid, err := url.PathUnescape(c.Param("uid"))
	if err != nil {
		return jsonapi.InvalidParameter("uid", err)
	}
	if uid == "." || uid == ".." {
		return jsonapi.InvalidParameter("uid", errors.New("the uid cannot be a dot segment"))
	}
	res, err := appaccount.Delete(inst, uid)
	return forwardAppAccounts(c, inst, res, err)
}

var errNoServerToSetUp = errors.New("no server to set up for this instance")

func (h *HTTPHandler) createMobileConfigLink(c echo.Context) error {
	inst, err := allowAppAccounts(c, feature.EnabledStrict)
	if err != nil {
		return err
	}
	if !config.HasAppAccounts(inst.ContextName) || inst.Email == "" {
		return jsonapi.NotFound(errors.New("no applicative accounts for this instance"))
	}
	servers, err := appaccount.GetServers(inst)
	if err != nil {
		return err
	}
	if !servers.HasPayload() {
		return jsonapi.NotFound(errNoServerToSetUp)
	}
	var creds appaccount.Credentials
	if err := decodeAppAccountBody(c, &creds); err != nil {
		return err
	}
	required := []struct{ field, value string }{
		{"uid", creds.UID}, {"name", creds.Name}, {"password", creds.Password},
	}
	for _, r := range required {
		if r.value == "" {
			return jsonapi.InvalidAttribute(r.field, fmt.Errorf("the %s is required", r.field))
		}
	}
	// Building the profile now refuses a servers flag that the GET could not
	// turn into a profile, rather than handing out a link that fails.
	if _, err := appaccount.MobileConfig(inst, creds, servers); err != nil {
		return err
	}
	token, expiresAt, err := appaccount.NewMobileConfigToken(inst, creds)
	if err != nil {
		return err
	}
	return c.JSON(http.StatusOK, echo.Map{
		"url":        inst.PageURL("/settings/app-accounts/mobileconfig/"+token, nil),
		"expires_at": expiresAt.UTC().Format(time.RFC3339),
	})
}

// getMobileConfig is public: the phone that scans the link is not signed in,
// so the token is the only credential.
func (h *HTTPHandler) getMobileConfig(c echo.Context) error {
	inst := middlewares.GetInstance(c)
	if !config.HasAppAccounts(inst.ContextName) || !appAccountsEnabled(inst, feature.EnabledStrict) {
		return jsonapi.NotFound(errors.New("no applicative accounts for this instance"))
	}
	creds, err := appaccount.ReadMobileConfigToken(inst, c.Param("token"))
	if err != nil {
		return jsonapi.NotFound(err)
	}
	servers, err := appaccount.GetServers(inst)
	if err != nil {
		return err
	}
	if !servers.HasPayload() {
		return jsonapi.NotFound(errNoServerToSetUp)
	}
	profile, err := appaccount.MobileConfig(inst, *creds, servers)
	if err != nil {
		return err
	}
	c.Response().Header().Set(echo.HeaderContentDisposition, `attachment; filename="app-account.mobileconfig"`)
	c.Response().Header().Set(echo.HeaderCacheControl, "no-store")
	return c.Blob(http.StatusOK, "application/x-apple-aspen-config", profile)
}

// allowAppAccounts refuses the call when the flag is off, and when a lookup of
// the flag fails, rather than trusting a lower-priority source.
func allowAppAccounts(c echo.Context, isEnabled func(*instance.Instance, string) (bool, error)) (*instance.Instance, error) {
	if err := middlewares.RequireSettingsApp(c); err != nil {
		return nil, err
	}
	inst := middlewares.GetInstance(c)
	if !appAccountsEnabled(inst, isEnabled) {
		return nil, jsonapi.Forbidden(errors.New("the applicative accounts are not enabled"))
	}
	return inst, nil
}

// appAccountsEnabled is false when the flag is off, and when a lookup of the
// flag fails.
func appAccountsEnabled(inst *instance.Instance, isEnabled func(*instance.Instance, string) (bool, error)) bool {
	enabled, err := isEnabled(inst, appAccountsFlag)
	if err != nil {
		inst.Logger().WithNamespace("app-accounts").Warnf("Cannot read the %s flag: %s", appAccountsFlag, err)
		return false
	}
	return enabled
}

// decodeAppAccountBody decodes a JSON body of maxAppAccountBody bytes at most.
func decodeAppAccountBody(c echo.Context, v any) error {
	req := c.Request()
	req.Body = http.MaxBytesReader(c.Response(), req.Body, maxAppAccountBody)
	if err := json.NewDecoder(req.Body).Decode(v); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return jsonapi.NewError(http.StatusRequestEntityTooLarge, "the request body is too large")
		}
		return jsonapi.BadJSON()
	}
	return nil
}

// forwardAppAccounts returns the LDAP-REST answer as is, except for a failure
// of LDAP-REST itself: its 401 means a wrong stack credential, not an expired
// session of the user.
func forwardAppAccounts(c echo.Context, inst *instance.Instance, res *appaccount.Response, err error) error {
	if errors.Is(err, appaccount.ErrNotConfigured) || errors.Is(err, appaccount.ErrNoEmail) {
		return jsonapi.NotFound(err)
	}
	if err != nil {
		inst.Logger().WithNamespace("app-accounts").Warnf("LDAP-REST call failed: %s", err)
		return jsonapi.BadGateway(errors.New("the applicative accounts API is unreachable"))
	}
	if res.StatusCode == http.StatusUnauthorized || res.StatusCode >= http.StatusInternalServerError {
		inst.Logger().WithNamespace("app-accounts").
			Warnf("LDAP-REST answered %d: %.512s", res.StatusCode, res.Body)
		return jsonapi.BadGateway(errors.New("the applicative accounts API failed"))
	}
	contentType := res.ContentType
	if contentType == "" {
		contentType = echo.MIMEApplicationJSON
	}
	return c.Blob(res.StatusCode, contentType, res.Body)
}
