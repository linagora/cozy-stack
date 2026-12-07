package ai

import (
	"errors"
	"net/http"
	"time"

	"github.com/cozy/cozy-stack/model/rag"
	"github.com/cozy/cozy-stack/pkg/jsonapi"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/labstack/echo/v4"
)

// usageTimeout is how long the stack waits for the quota service to give the
// usage: a person waits for the Settings page, and not for ever. It is longer
// than the wait for an admission, which the work does not outlast. A variable so
// that tests can shorten it.
var usageTimeout = 5 * time.Second

// Usage is the route of the Settings app to read what the owner of the instance
// has used of their AI quota. Settings runs on a host per user and does not call
// the quota service: the stack does, with its own key, for the owner of the
// instance, and gives the answer as it is.
//
// Only the Settings app reads it, with its own token, like the other routes that
// are about the owner of the instance. It answers 404 when there is no usage to
// read (no quota service, an instance that does not say who its owner is, an
// owner the quota service does not know) and 503 when the quota service does not
// give it. The reason of a 503 (the status of the quota service, or the network
// error) goes to the logs, not to the client.
func Usage(c echo.Context) error {
	if err := middlewares.RequireSettingsApp(c); err != nil {
		return err
	}
	inst := middlewares.GetInstance(c)
	body, err := rag.Usage(c.Request().Context(), inst, usageTimeout)
	switch {
	case errors.Is(err, rag.ErrNoQuotaService), errors.Is(err, rag.ErrNoOwner), errors.Is(err, rag.ErrUnknownOwner):
		return jsonapi.NotFound(err)
	case err != nil:
		inst.Logger().WithNamespace("rag").Warnf("AI usage: the quota service gave none: %s", err)
		return jsonapi.ServiceUnavailable(errors.New("the AI usage is not available"))
	}
	// It is personal data
	c.Response().Header().Set(echo.HeaderCacheControl, "no-store")
	return c.Blob(http.StatusOK, echo.MIMEApplicationJSON, body)
}
