package middlewares

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/cozy/cozy-stack/model/bitwarden"
	"github.com/cozy/cozy-stack/model/feature"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/move"
	"github.com/cozy/cozy-stack/model/oauth"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/assets"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/jsonapi"
	"github.com/labstack/echo/v4"
	"golang.org/x/net/idna"
)

// NeedInstance is an echo middleware which will display an error
// if there is no instance.
func NeedInstance(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		if c.Get("instance") != nil {
			return next(c)
		}
		host, err := idna.ToUnicode(c.Request().Host)
		if err != nil {
			return err
		}
		i, err := lifecycle.GetInstance(host)
		if err != nil {
			var errHTTP *echo.HTTPError
			switch err {
			case instance.ErrNotFound:
				if oldInstance, err := instance.FindByOldDomain(host); err == nil {
					if isPasswordManagerRequest(c, oldInstance) {
						moved, err := lifecycle.GetInstance(oldInstance.Domain)
						if err != nil {
							return err
						}
						c.Set("instance", moved)
						return next(c)
					}
					newURL := url.URL{
						Scheme:   oldInstance.Scheme(),
						Host:     oldInstance.Domain,
						Path:     c.Request().URL.Path,
						RawQuery: c.Request().URL.RawQuery,
					}
					return c.Redirect(http.StatusPermanentRedirect, newURL.String())
				}
				err = instance.ErrNotFound
				errHTTP = echo.NewHTTPError(http.StatusNotFound, err)
			case instance.ErrIllegalDomain:
				err = instance.ErrNotFound
				errHTTP = echo.NewHTTPError(http.StatusNotFound, err)
			default:
				errHTTP = echo.NewHTTPError(http.StatusInternalServerError, err)
			}
			errHTTP.Internal = err
			return errHTTP
		}
		c.Set("instance", i.WithContextualDomain(host))
		return next(c)
	}
}

// isPasswordManagerRequest tells the requests of the password managers, which
// keep the address they logged in with. An HTTP client drops Authorization
// when it follows a redirect to another host, and the Android app does not
// follow a 308 at all: these requests are answered on the old domain, as the
// realtime websockets, which never follow a redirect, whatever their client.
// The other requests still get the redirect, as the sharing sync and the
// desktop client learn the new domain from it.
func isPasswordManagerRequest(c echo.Context, inst *instance.Instance) bool {
	req := c.Request()
	if strings.HasPrefix(req.URL.Path, "/bitwarden/") || isRealtimeWebsocket(req) {
		return true
	}
	token := GetRequestToken(c)
	if token == "" {
		return false
	}
	claims, err := ExtractClaims(c, inst, token)
	if err != nil {
		return false
	}
	return claims.Scope == oauth.BuildLinkedAppScope(consts.PassSlug) ||
		claims.Scope == bitwarden.BitwardenScope
}

// isRealtimeWebsocket tells the opening of a realtime websocket, the only
// ones a client keeps open on the instance (the bitwarden hub is under
// /bitwarden/).
func isRealtimeWebsocket(req *http.Request) bool {
	if !strings.EqualFold(req.Header.Get(echo.HeaderUpgrade), "websocket") {
		return false
	}
	path := req.URL.Path
	if path == "/realtime/" {
		return true
	}
	driveID, ok := strings.CutPrefix(path, "/sharings/drives/")
	driveID, ok2 := strings.CutSuffix(driveID, "/realtime")
	return ok && ok2 && driveID != "" && !strings.Contains(driveID, "/")
}

// CheckInstanceDeleting is a middleware that blocks the routing access for
// instances with the deleting flag set.
func CheckInstanceDeleting(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		i := GetInstance(c)
		if i.Deleting {
			err := instance.ErrNotFound
			errHTTP := echo.NewHTTPError(http.StatusNotFound, err)
			errHTTP.Internal = err
			return errHTTP
		}
		return next(c)
	}
}

// CheckInstanceBlocked is a middleware that blocks the routing access (for
// instance if the term-of-services have not been signed and have reach its
// deadline)
func CheckInstanceBlocked(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		i := GetInstance(c)
		if _, ok := GetCLIPermission(c); ok {
			return next(c)
		}
		if i.CheckInstanceBlocked() {
			return handleBlockedInstance(c, i, next)
		}
		return next(c)
	}
}

func handleBlockedInstance(c echo.Context, i *instance.Instance, next echo.HandlerFunc) error {
	returnCode := http.StatusServiceUnavailable
	contentType := AcceptedContentType(c)

	if c.Request().URL.Path == "/robots.txt" {
		if f, ok := assets.Get("/robots.txt", i.ContextName); ok {
			_, err := io.Copy(c.Response(), f.Reader())
			return err
		}
	}

	// Standard checks
	if i.BlockingReason == instance.BlockedLoginFailed.Code {
		return c.Render(returnCode, "instance_blocked.html", echo.Map{
			"Domain":       i.ContextualDomain(),
			"ContextName":  i.ContextName,
			"Locale":       i.Locale,
			"Title":        i.TemplateTitle(),
			"Favicon":      Favicon(i),
			"Reason":       i.Translate(instance.BlockedLoginFailed.Message),
			"SupportEmail": i.SupportEmailAddress(),
		})
	}

	// Allow konnectors to be run for the delete accounts hook just before
	// moving a Cozy.
	if move.GetStore().AllowDeleteAccounts(i) {
		perms, err := GetPermission(c)
		if err == nil && perms.Type == permission.TypeKonnector {
			return next(c)
		}
	}

	if i.BlockingReason == instance.BlockedImporting.Code ||
		i.BlockingReason == instance.BlockedMoving.Code {
		// Allow requests to the importing page
		if strings.HasPrefix(c.Request().URL.Path, "/move/") {
			return next(c)
		}
		switch contentType {
		case jsonapi.ContentType, echo.MIMEApplicationJSON:
			reason := i.Translate(instance.BlockedPaymentFailed.Message)
			return c.JSON(returnCode, echo.Map{"error": reason})
		default:
			return c.Redirect(http.StatusFound, i.PageURL("/move/importing", nil))
		}
	}

	if url, _ := i.ManagerURL(instance.ManagerBlockedURL); url != "" && IsLoggedIn(c) {
		switch contentType {
		case jsonapi.ContentType, echo.MIMEApplicationJSON:
			warnings := warningOrBlocked(i, returnCode)
			return c.JSON(returnCode, warnings)
		default:
			return c.Redirect(http.StatusFound, url)
		}
	}

	// Fallback by trying to determine the blocking reason
	reason := i.BlockingReason
	if reason == instance.BlockedPaymentFailed.Code {
		returnCode = http.StatusPaymentRequired
		reason = i.Translate(instance.BlockedPaymentFailed.Message)
	}

	switch contentType {
	case jsonapi.ContentType, echo.MIMEApplicationJSON:
		warnings := warningOrBlocked(i, returnCode)
		return c.JSON(returnCode, warnings)
	default:
		return c.Render(returnCode, "instance_blocked.html", echo.Map{
			"Domain":       i.ContextualDomain(),
			"ContextName":  i.ContextName,
			"Locale":       i.Locale,
			"Title":        i.TemplateTitle(),
			"Favicon":      Favicon(i),
			"Reason":       reason,
			"SupportEmail": i.SupportEmailAddress(),
		})
	}
}

func warningOrBlocked(i *instance.Instance, returnCode int) []*jsonapi.Error {
	warnings := ListWarnings(i)
	if len(warnings) == 0 {
		warnings = []*jsonapi.Error{
			{
				Status: returnCode,
				Title:  "Blocked",
				Code:   instance.BlockedUnknown.Code,
				Detail: i.Translate(instance.BlockedUnknown.Message),
			},
		}
	}
	return warnings
}

// CheckOnboardingNotFinished checks if there is the instance needs to complete
// its onboarding
func CheckOnboardingNotFinished(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		i := GetInstance(c)
		if !i.OnboardingFinished {
			return RenderNeedOnboarding(c, i)
		}
		return next(c)
	}
}

// RenderNeedOnboarding renders the page that tells the user that they have to
// confirm their email address and choose a password before using their Cozy.
func RenderNeedOnboarding(c echo.Context, inst *instance.Instance) error {
	return c.Render(http.StatusOK, "need_onboarding.html", echo.Map{
		"Domain":       inst.ContextualDomain(),
		"ContextName":  inst.ContextName,
		"Locale":       inst.Locale,
		"Title":        inst.TemplateTitle(),
		"Favicon":      Favicon(inst),
		"SupportEmail": inst.SupportEmailAddress(),
		"UUID":         inst.UUID,
	})
}

// CheckTOSDeadlineExpired checks if there is not signed ToS and the deadline is
// exceeded
func CheckTOSDeadlineExpired(next echo.HandlerFunc) echo.HandlerFunc {
	return func(c echo.Context) error {
		i := GetInstance(c)
		if _, ok := GetCLIPermission(c); ok {
			return next(c)
		}

		if i.TOSDeadlineExpired() {
			redirect, _ := i.ManagerURL(instance.ManagerTOSURL)
			switch AcceptedContentType(c) {
			case jsonapi.ContentType, echo.MIMEApplicationJSON:
				return c.JSON(http.StatusPaymentRequired, ListWarnings(i))
			default:
				return c.Redirect(http.StatusFound, redirect)
			}
		}
		return next(c)
	}
}

// CheckOAuthClientsLimitExceeded checks if there are more OAuth clients
// connected by the user than what their plan allows
func CheckOAuthClientsLimitExceeded(c echo.Context) (bool, error) {
	i := GetInstance(c)
	if _, ok := GetCLIPermission(c); ok {
		return false, nil
	}

	slug := c.Get("slug").(string)
	if slug == consts.SettingsSlug {
		return false, nil
	}

	flags, err := feature.GetFlags(i)
	if err != nil {
		return true, echo.NewHTTPError(http.StatusInternalServerError, fmt.Errorf("Could not get flags: %w", err))
	}

	if clientsLimit, ok := flags.M["cozy.oauthclients.max"].(float64); ok && clientsLimit >= 0 {
		_, exceeded := oauth.CheckOAuthClientsLimitReached(i, int(clientsLimit))
		if exceeded {
			reqURL := c.Request().URL
			subdomain := i.SubDomain(slug)
			subdomain.Path = reqURL.Path
			subdomain.RawQuery = reqURL.RawQuery
			subdomain.Fragment = reqURL.Fragment
			q := url.Values{"redirect": {subdomain.String()}}

			return true, c.Redirect(http.StatusSeeOther, i.PageURL("/settings/clients/limit-exceeded", q))
		}
	}

	return false, nil
}

// GetInstance will return the instance linked to the given echo
// context or panic if none exists
func GetInstance(c echo.Context) *instance.Instance {
	return c.Get("instance").(*instance.Instance)
}

// GetInstanceSafe will return the instance linked to the given echo
// context
func GetInstanceSafe(c echo.Context) (*instance.Instance, bool) {
	i := c.Get("instance")
	if i == nil {
		return nil, false
	}
	inst, ok := i.(*instance.Instance)
	return inst, ok
}

func SetInstance(c echo.Context, inst *instance.Instance) {
	c.Set("instance", inst)
}
