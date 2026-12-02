package settings

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/cozy/cozy-stack/model/appaccount"
	"github.com/cozy/cozy-stack/model/feature"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/jsonapi"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/labstack/echo/v4"
)

const appAccountsFlag = "settings.applicative-accounts.enabled"

// maxAppAccountBody bounds the creation request, which only carries a name.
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
	req := c.Request()
	req.Body = http.MaxBytesReader(c.Response(), req.Body, maxAppAccountBody)
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return jsonapi.NewError(http.StatusRequestEntityTooLarge, "the request body is too large")
		}
		return jsonapi.BadJSON()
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

// allowAppAccounts refuses the call when the flag is off, and when a lookup of
// the flag fails, rather than trusting a lower-priority source.
func allowAppAccounts(c echo.Context, isEnabled func(*instance.Instance, string) (bool, error)) (*instance.Instance, error) {
	if err := middlewares.RequireSettingsApp(c); err != nil {
		return nil, err
	}
	inst := middlewares.GetInstance(c)
	enabled, err := isEnabled(inst, appAccountsFlag)
	if err != nil {
		inst.Logger().WithNamespace("app-accounts").Warnf("Cannot read the %s flag: %s", appAccountsFlag, err)
	}
	if err != nil || !enabled {
		return nil, jsonapi.Forbidden(errors.New("the applicative accounts are not enabled"))
	}
	return inst, nil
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
