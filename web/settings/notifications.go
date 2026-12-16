package settings

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/cozy/cozy-stack/model/permission"
	csettings "github.com/cozy/cozy-stack/model/settings"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/jsonapi"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/labstack/echo/v4"
)

type apiNotifications struct {
	*csettings.NotificationPreferences
}

func (n *apiNotifications) Relationships() jsonapi.RelationshipMap { return nil }
func (n *apiNotifications) Included() []jsonapi.Object             { return nil }
func (n *apiNotifications) Links() *jsonapi.LinksList {
	return &jsonapi.LinksList{Self: "/settings/notifications"}
}

func (h *HTTPHandler) getNotifications(c echo.Context) error {
	if err := middlewares.Allow(c, permission.GET, csettings.DefaultNotificationPreferences()); err != nil {
		return err
	}
	prefs, err := csettings.GetNotificationPreferences(middlewares.GetInstance(c))
	if err != nil {
		return err
	}
	return jsonapi.Data(c, http.StatusOK, &apiNotifications{prefs}, nil)
}

func (h *HTTPHandler) updateNotifications(c echo.Context) error {
	inst := middlewares.GetInstance(c)

	prefs := csettings.DefaultNotificationPreferences()
	if err := middlewares.Allow(c, permission.PUT, prefs); err != nil {
		return err
	}

	obj, err := jsonapi.Bind(c.Request().Body, nil)
	if err != nil {
		return err
	}
	if obj.Attributes == nil {
		return jsonapi.BadJSON()
	}
	if prefs.Mail, err = parseMailPreferences(*obj.Attributes); err != nil {
		return jsonapi.InvalidAttribute("mail", err)
	}
	prefs.SetRev(obj.Meta.Rev)

	old, err := csettings.GetNotificationPreferences(inst)
	if err != nil {
		return err
	}
	if prefs.Rev() == "" {
		err = couchdb.CreateNamedDoc(inst, prefs)
	} else {
		err = couchdb.UpdateDocWithOld(inst, prefs, old)
	}
	if err != nil {
		return err
	}
	return jsonapi.Data(c, http.StatusOK, &apiNotifications{prefs}, nil)
}

func parseMailPreferences(attributes []byte) (csettings.MailNotificationPreferences, error) {
	var attrs struct {
		Mail struct {
			Frequency string           `json:"frequency"`
			Events    map[string]*bool `json:"events"`
		} `json:"mail"`
	}
	mail := csettings.MailNotificationPreferences{Events: map[string]bool{}}
	decoder := json.NewDecoder(bytes.NewReader(attributes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&attrs); err != nil {
		return mail, err
	}
	mail.Frequency = attrs.Mail.Frequency
	for event, enabled := range attrs.Mail.Events {
		if enabled == nil {
			return mail, fmt.Errorf("missing value for event %q", event)
		}
		mail.Events[event] = *enabled
	}
	return mail, mail.Validate()
}
