// Package settings regroups some API methods to facilitate the usage of the
// io.cozy settings documents.
package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/cozy/cozy-stack/model/instance/instancepatch"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/jsonapi"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/labstack/echo/v4"
)

type apiInstance struct {
	doc *couchdb.JSONDoc
}

func (i *apiInstance) ID() string                             { return i.doc.ID() }
func (i *apiInstance) Rev() string                            { return i.doc.Rev() }
func (i *apiInstance) DocType() string                        { return consts.Settings }
func (i *apiInstance) Clone() couchdb.Doc                     { return i }
func (i *apiInstance) SetID(id string)                        { i.doc.SetID(id) }
func (i *apiInstance) SetRev(rev string)                      { i.doc.SetRev(rev) }
func (i *apiInstance) Relationships() jsonapi.RelationshipMap { return nil }
func (i *apiInstance) Included() []jsonapi.Object             { return nil }
func (i *apiInstance) Links() *jsonapi.LinksList {
	return &jsonapi.LinksList{Self: "/settings/instance"}
}

func (i *apiInstance) MarshalJSON() ([]byte, error) {
	return json.Marshal(i.doc)
}

func (h *HTTPHandler) getInstance(c echo.Context) error {
	inst := middlewares.GetInstance(c)

	doc, err := inst.SettingsDocument()
	if err != nil {
		return err
	}

	doc.M["locale"] = inst.Locale
	doc.M["onboarding_finished"] = inst.OnboardingFinished
	if inst.PasswordDefined != nil {
		doc.M["password_defined"] = *inst.PasswordDefined
	}
	doc.M["auto_update"] = !inst.NoAutoUpdate
	doc.M["auth_mode"] = instance.AuthModeToString(inst.AuthMode)
	doc.M["tos"] = inst.TOSSigned
	doc.M["tos_latest"] = inst.TOSLatest
	doc.M["uuid"] = inst.UUID
	doc.M["oidc_id"] = inst.OIDCID
	doc.M["org_domain"] = inst.OrgDomain
	doc.M["org_id"] = inst.OrgID
	if oidcConfig, ok := config.GetOIDC(inst.ContextName); ok {
		if logoutURL, ok := oidcConfig["logout_url"].(string); ok && logoutURL != "" {
			doc.M["oidc_logout_url"] = logoutURL
		}
	}
	doc.M["context"] = inst.ContextName
	if len(inst.Sponsorships) > 0 {
		doc.M["sponsorships"] = inst.Sponsorships
	}
	// XXX we had a bug where the default_redirection was filled by a full URL
	// instead of slug+path, and we fix it when this endpoint is called.
	if value, ok := doc.M["default_redirection"].(string); !ok || strings.HasPrefix(value, "http") {
		doc.M["default_redirection"] = inst.DefaultAppAndPath()
	}

	// Allow any application with a token, but not the visitors of a share
	pdoc, err := middlewares.GetPermission(c)
	if err != nil {
		return err
	}
	switch pdoc.Type {
	case permission.TypeShareByLink, permission.TypeSharePreview, permission.TypeShareInteract:
		return middlewares.ErrForbidden
	case permission.TypeOauth:
		// The stack of another member of a sharing: its token is only for that
		// sharing, and unlike the kind of its client, it can't be changed.
		if !pdoc.Permissions.Some(func(r permission.Rule) bool { return r.Type != consts.Sharings }) {
			return middlewares.ErrForbidden
		}
	}

	if url, err := h.svc.GetLegalNoticeUrl(inst); err != nil {
		inst.Logger().WithNamespace("settings").
			Warnf("Failed to fetch the legal notice URL from the cloudery: %s", err)
	} else if url != "" {
		doc.M["legal_notice_url"] = url
	}
	return jsonapi.Data(c, http.StatusOK, &apiInstance{doc}, nil)
}

func (h *HTTPHandler) updateInstance(c echo.Context) error {
	inst := middlewares.GetInstance(c)

	doc := &couchdb.JSONDoc{}
	obj, err := jsonapi.Bind(c.Request().Body, doc)
	if err != nil {
		return err
	}

	if doc.M == nil {
		return jsonapi.BadJSON()
	}

	doc.Type = consts.Settings
	doc.SetID(consts.InstanceSettingsID)
	doc.SetRev(obj.Meta.Rev)

	if err = middlewares.Allow(c, permission.PUT, doc); err != nil {
		return err
	}

	var current *couchdb.JSONDoc // the stored settings, when already loaded
	pdoc, err := middlewares.GetPermission(c)
	if err != nil || pdoc.Type != permission.TypeCLI {
		delete(doc.M, "auth_mode")
		delete(doc.M, "tos")
		delete(doc.M, "tos_latest")
		delete(doc.M, "uuid")
		delete(doc.M, "context")
		delete(doc.M, "sponsorships")
		delete(doc.M, "oidc_id")

		// email and pending_email are never set through this generic update:
		// changing the email must go through the passphrase-protected
		// POST /settings/email flow (or the exempt CLI/admin path above), as it
		// is the delivery address for password-reset, 2FA and magic-link mails.
		// On signup-managed contexts, phone and recovery_email are additionally
		// owned by the external signup flow (their RabbitMQ event handlers), so
		// they are locked too. Restore the stored values so a client cannot set
		// them directly (e.g. an email to another user's address, bypassing
		// verification) nor erase them with a partial update. The settings doc is
		// replaced wholesale on patch, so the stored value is put back rather than
		// the incoming one merely dropped; a read failure aborts the request
		// instead of risking a wipe.
		// matrix_id is guarded for the same reason: it is the account's Matrix
		// identity downstream, so a client must not claim another one nor drop it.
		guarded := []string{"email", "pending_email", "matrix_id"}
		if inst.HasSignup() {
			guarded = append(guarded, "phone", "recovery_email")
		}
		current, err = inst.SettingsDocument()
		if err != nil {
			return err
		}
		for _, field := range guarded {
			if v, ok := current.M[field]; ok {
				doc.M[field] = v
			} else {
				delete(doc.M, field)
			}
		}
	}

	if err := checkInstanceSettings(inst, doc, current); err != nil {
		return err
	}

	if err := instancepatch.Apply(inst, &lifecycle.Options{SettingsObj: doc}); err != nil {
		return err
	}

	doc.M["locale"] = inst.Locale
	doc.M["onboarding_finished"] = inst.OnboardingFinished
	doc.M["auto_update"] = !inst.NoAutoUpdate
	doc.M["auth_mode"] = instance.AuthModeToString(inst.AuthMode)
	doc.M["tos"] = inst.TOSSigned
	doc.M["tos_latest"] = inst.TOSLatest
	doc.M["uuid"] = inst.UUID
	doc.M["oidc_id"] = inst.OIDCID
	doc.M["org_domain"] = inst.OrgDomain
	doc.M["org_id"] = inst.OrgID
	if oidcConfig, ok := config.GetOIDC(inst.ContextName); ok {
		if logoutURL, ok := oidcConfig["logout_url"].(string); ok && logoutURL != "" {
			doc.M["oidc_logout_url"] = logoutURL
		}
	}
	doc.M["context"] = inst.ContextName

	return jsonapi.Data(c, http.StatusOK, &apiInstance{doc}, nil)
}

// settingsOnlyLocales are offered by the Settings app, but the stack itself
// speaks English to their users: its catalogs are not complete in them.
var settingsOnlyLocales = []string{"ru", "vi"}

// checkInstanceSettings refuses a new locale, time zone or context that the
// stack cannot use. current is the stored settings document, or nil if not
// loaded yet.
func checkInstanceSettings(inst *instance.Instance, doc, current *couchdb.JSONDoc) error {
	if same, err := checkSetting(doc, "locale", inst.Locale, func(l string) bool {
		return slices.Contains(consts.SupportedLocales, l) || slices.Contains(settingsOnlyLocales, l)
	}); err != nil {
		return err
	} else if same {
		// Left out of the patch, so a conflict retry cannot write it again
		// over a concurrent repair.
		delete(doc.M, "locale")
	}
	if same, err := checkSetting(doc, "context", inst.ContextName, func(name string) bool {
		_, inContexts := config.GetConfig().Contexts[name]
		_, inRegistries := config.GetConfig().Registries[name]
		return inContexts || inRegistries
	}); err != nil {
		return err
	} else if same {
		delete(doc.M, "context")
	}
	if doc.M["tz"] == nil {
		return nil
	}
	if current == nil {
		var err error
		if current, err = inst.SettingsDocument(); err != nil {
			return err
		}
	}
	// The zone stays in doc even when unchanged, as it replaces the whole
	// settings document. LoadLocation also accepts "" (UTC) and "Local" (the
	// host's zone), which are not IANA identifiers clients can use.
	_, err := checkSetting(doc, "tz", current.M["tz"], func(tz string) bool {
		_, err := time.LoadLocation(tz)
		return err == nil && tz != "" && tz != "Local"
	})
	return err
}

// checkSetting checks the attribute key of doc: absent, null or the stored
// value is accepted, another one must be a string that valid accepts. It tells
// if the value is the stored one.
func checkSetting(doc *couchdb.JSONDoc, key string, stored interface{}, valid func(string) bool) (bool, error) {
	v := doc.M[key]
	if v == nil {
		return false, nil
	}
	if reflect.DeepEqual(v, stored) {
		return true, nil
	}
	s, ok := v.(string)
	if !ok {
		return false, jsonapi.BadRequest(fmt.Errorf("%s must be a string", key))
	}
	if !valid(s) {
		return false, jsonapi.BadRequest(fmt.Errorf("invalid %s %q", key, s))
	}
	return false, nil
}

func (h *HTTPHandler) updateInstanceTOS(c echo.Context) error {
	inst := middlewares.GetInstance(c)

	// Allow any request from OAuth tokens to use this route
	pdoc, err := middlewares.GetPermission(c)
	if err != nil {
		return err
	}
	if pdoc.Type != permission.TypeOauth && pdoc.Type != permission.TypeCLI {
		return echo.NewHTTPError(http.StatusForbidden)
	}

	if err := lifecycle.ManagerSignTOS(inst, c.Request(), instancepatch.Apply); err != nil {
		return err
	}

	return c.NoContent(http.StatusNoContent)
}

func (h *HTTPHandler) updateInstanceAuthMode(c echo.Context) error {
	inst := middlewares.GetInstance(c)

	if err := middlewares.AllowWholeType(c, permission.PUT, consts.Settings); err != nil {
		return err
	}

	args := struct {
		AuthMode                string `json:"auth_mode"`
		TwoFactorActivationCode string `json:"two_factor_activation_code"`
	}{}
	if err := c.Bind(&args); err != nil {
		return err
	}

	authMode, err := instance.StringToAuthMode(args.AuthMode)
	if err != nil {
		return jsonapi.BadRequest(err)
	}
	if inst.HasAuthMode(authMode) {
		return c.NoContent(http.StatusNoContent)
	}

	switch authMode {
	case instance.Basic:
	case instance.TwoFactorMail:
		if args.TwoFactorActivationCode == "" {
			if err = lifecycle.SendMailConfirmationCode(inst); err != nil {
				return err
			}
			return c.NoContent(http.StatusNoContent)
		}
		if ok := inst.ValidateMailConfirmationCode(args.TwoFactorActivationCode); !ok {
			return c.NoContent(http.StatusUnprocessableEntity)
		}
	}

	err = instancepatch.Apply(inst, &lifecycle.Options{AuthMode: args.AuthMode})
	if err != nil {
		return err
	}

	return c.NoContent(http.StatusNoContent)
}

func (h *HTTPHandler) askInstanceDeletion(c echo.Context) error {
	if err := middlewares.RequireSettingsApp(c); err != nil {
		return err
	}

	inst := middlewares.GetInstance(c)
	if err := lifecycle.AskDeletion(inst); err != nil {
		return err
	}
	return c.NoContent(http.StatusNoContent)
}

func (h *HTTPHandler) forceInstanceDeletion(c echo.Context) error {
	if err := middlewares.RequireSettingsApp(c); err != nil {
		return err
	}

	inst := middlewares.GetInstance(c)

	msg := rabbitmq.UserDeletionRequestedMessage{
		WorkplaceFqdn: inst.Domain,
		Reason:        "user_request",
		RequestedBy:   "cozy-stack",
		RequestedAt:   time.Now().UnixMilli(),
	}
	if err := h.rmq.Publish(c.Request().Context(), rabbitmq.PublishRequest{
		ContextName: inst.ContextName,
		Exchange:    rabbitmq.ExchangeAuth,
		RoutingKey:  rabbitmq.RoutingKeyUserDeletionRequested,
		Payload:     msg,
	}); err != nil {
		if errors.Is(err, rabbitmq.ErrNotConfigured) {
			explicitErr := errors.New("force instance deletion requires RabbitMQ to be configured")
			inst.Logger().Errorf("Force instance deletion publish failed: %s", err)
			return jsonapi.InternalServerError(explicitErr)
		}
		inst.Logger().Errorf("Force instance deletion publish failed: %s", err)
		return jsonapi.InternalServerError(err)
	}
	inst.Logger().Infof(
		"Force instance deletion requested: published %s to %s",
		rabbitmq.RoutingKeyUserDeletionRequested,
		rabbitmq.ExchangeAuth,
	)

	return c.NoContent(http.StatusNoContent)
}

func (h *HTTPHandler) clearMovedFrom(c echo.Context) error {
	if !middlewares.IsLoggedIn(c) {
		return echo.NewHTTPError(http.StatusForbidden)
	}

	inst := middlewares.GetInstance(c)
	doc, err := inst.SettingsDocument()
	if err != nil {
		return err
	}

	if doc.M["moved_from"] != nil {
		delete(doc.M, "moved_from")
		if err := couchdb.UpdateDoc(inst, doc); err != nil {
			return err
		}
	}

	return c.NoContent(http.StatusNoContent)
}
