package middlewares

import (
	"github.com/cozy/cozy-stack/model/app"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/labstack/echo/v4"
)

const contextWebapps = "webapps"

// GetWebapp returns the manifest of an installed webapp, read once per
// request: several steps of a request (permissions, token exchange, intent)
// need the manifest of the same app. The key has the instance, as a request
// can switch instances (the shared drive proxy). A nil context reads the
// manifest without keeping it. Like the echo context, it is for the goroutine
// of the request only.
func GetWebapp(c echo.Context, inst *instance.Instance, slug string) (*app.WebappManifest, error) {
	if c == nil {
		return app.GetWebappBySlug(inst, slug)
	}
	key := inst.DBPrefix() + "/" + slug
	webapps, _ := c.Get(contextWebapps).(map[string]*app.WebappManifest)
	if man, ok := webapps[key]; ok {
		return man, nil
	}
	man, err := app.GetWebappBySlug(inst, slug)
	if err != nil {
		return nil, err
	}
	if webapps == nil {
		webapps = make(map[string]*app.WebappManifest)
		c.Set(contextWebapps, webapps)
	}
	webapps[key] = man
	return man, nil
}

// ClientURL returns the client URL of a webapp (app.ClientURLFor), with its
// manifest read once per request, or its cozy subdomain if it is not found.
func ClientURL(c echo.Context, inst *instance.Instance, slug string) string {
	manifest, err := GetWebapp(c, inst, slug)
	if err != nil {
		return app.DefaultClientURL(inst, slug)
	}
	return app.ClientURLFor(inst, manifest)
}
