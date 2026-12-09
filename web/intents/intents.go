package intents

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/cozy/cozy-stack/model/app"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/intent"
	"github.com/cozy/cozy-stack/model/oauth"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/jsonapi"
	"github.com/cozy/cozy-stack/web/auth"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/gofrs/uuid/v5"
	"github.com/labstack/echo/v4"
)

type apiIntent struct {
	doc         *intent.Intent
	ins         *instance.Instance
	sessionCode string
	// clientURL is the client URL of the app that asked the intent, resolved
	// once by newAPIIntent
	clientURL string
	// inlined is the intent served in the page of its service, whose readers
	// do not need the link to the permissions of the client
	inlined bool
}

func (i *apiIntent) ID() string                             { return i.doc.ID() }
func (i *apiIntent) Rev() string                            { return i.doc.Rev() }
func (i *apiIntent) DocType() string                        { return consts.Intents }
func (i *apiIntent) Clone() couchdb.Doc                     { return i }
func (i *apiIntent) SetID(id string)                        { i.doc.SetID(id) }
func (i *apiIntent) SetRev(rev string)                      { i.doc.SetRev(rev) }
func (i *apiIntent) Relationships() jsonapi.RelationshipMap { return nil }
func (i *apiIntent) Included() []jsonapi.Object             { return nil }
func (i *apiIntent) Links() *jsonapi.LinksList {
	parts := strings.SplitN(i.doc.Client, "/", 2)
	if len(parts) < 2 {
		return nil
	}
	if i.inlined {
		// The link to the permissions costs a _find on io.cozy.permissions
		return &jsonapi.LinksList{Self: "/intents/" + i.ID()}
	}
	perms, err := permission.GetForWebapp(i.ins, parts[1])
	if err != nil {
		return nil
	}
	return &jsonapi.LinksList{
		Self:  "/intents/" + i.ID(),
		Perms: "/permissions/" + perms.ID(),
	}
}

// apiIntentAttributes are the attributes of an intent in the JSON-API
type apiIntentAttributes struct {
	*intent.Intent
	// FrameAncestors are the origins that may frame a service of the intent
	FrameAncestors []string `json:"frameAncestors,omitempty"`
}

// In the JSON-API, the client is the domain of the client-side app that
// asked the intent (it is used for postMessage), and frameAncestors the
// origins that may frame its services
func (i *apiIntent) MarshalJSON() ([]byte, error) {
	output := i.doc.Clone().(*intent.Intent)
	var ancestors []string
	parts := strings.SplitN(output.Client, "/", 2)
	if len(parts) < 2 {
		output.Client = ""
	} else {
		output.Client = i.clientURL
		// As handleIntent: only a webapp client can frame a service
		if parts[0] == consts.Apps {
			ancestors = app.FrameAncestorOrigins(output.Client, app.DefaultClientURL(i.ins, parts[1]))
		}
	}
	if i.sessionCode != "" {
		addSessionCodeToServices(i.ins, output.Services, i.sessionCode)
	}
	return json.Marshal(apiIntentAttributes{Intent: output, FrameAncestors: ancestors})
}

// newAPIIntent resolves the client URL of the intent, with the manifest of
// the client app read once per request (a nil context reads it).
func newAPIIntent(c echo.Context, doc *intent.Intent, ins *instance.Instance) *apiIntent {
	api := &apiIntent{doc: doc, ins: ins}
	if _, slug, ok := strings.Cut(doc.Client, "/"); ok {
		api.clientURL = app.DefaultClientURL(ins, slug)
		if manifest, err := middlewares.GetWebapp(c, ins, slug); err == nil {
			api.clientURL = app.ClientURLFor(ins, manifest)
		}
	}
	return api
}

func RequestAppSourceID(pdoc *permission.Permission) string {
	if pdoc.Type != permission.TypeOauth {
		return pdoc.SourceID
	}

	oc, ok := pdoc.Client.(*oauth.Client)
	if !ok {
		return pdoc.SourceID
	}

	if slug := oauth.GetLinkedAppSlug(oc.SoftwareID); slug != "" {
		return consts.Apps + "/" + slug
	}

	return pdoc.SourceID
}

func createIntent(c echo.Context) error {
	instance := middlewares.GetInstance(c)
	grant, err := createIntentSessionCodeGrant(c, instance)
	if err != nil {
		return err
	}
	intent := &intent.Intent{}
	if _, err = jsonapi.Bind(c.Request().Body, intent); err != nil {
		return err
	}
	if intent.Action == "" {
		return jsonapi.InvalidParameter("action", errors.New("Action is missing"))
	}
	if intent.Type == "" {
		return jsonapi.InvalidParameter("type", errors.New("Type is missing"))
	}
	intent.Client = RequestAppSourceID(grant.Permission)
	// The id is chosen here, as the hrefs of the services hold it, so that the
	// intent is written once.
	uid, err := uuid.NewV7()
	if err != nil {
		return jsonapi.InternalServerError(err)
	}
	intent.SetID(strings.ReplaceAll(uid.String(), "-", ""))
	intent.SetRev("")
	intent.Services = nil
	if err = intent.FillServices(instance); err != nil {
		return wrapIntentsError(err)
	}
	// Fill available webapps only if there are no services found
	if len(intent.Services) == 0 {
		if err = intent.FillAvailableWebapps(instance); err != nil {
			return wrapIntentsError(err)
		}
	}
	if err = couchdb.CreateNamedDocWithDB(instance, intent); err != nil {
		return wrapIntentsError(err)
	}
	sessionCode := ""
	if grant.Source != "" && hasCozyService(instance, intent.Services) {
		sessionCode, err = auth.MintSessionCode(c, instance, grant.Source)
		if err != nil {
			return jsonapi.InternalServerError(err)
		}
	}
	api := newAPIIntent(c, intent, instance)
	api.sessionCode = sessionCode
	return jsonapi.Data(c, http.StatusOK, api, nil)
}

func createIntentSessionCodeGrant(c echo.Context, inst *instance.Instance) (auth.SessionCodeGrant, error) {
	if c.QueryParam("force_session_id") != "true" {
		pdoc, err := middlewares.GetPermission(c)
		if err != nil {
			return auth.SessionCodeGrant{}, echo.NewHTTPError(http.StatusForbidden)
		}
		return auth.SessionCodeGrant{Permission: pdoc}, nil
	}

	grant, ok := auth.AuthorizeSessionCodeToken(c, inst)
	if !ok {
		return auth.SessionCodeGrant{}, echo.NewHTTPError(http.StatusForbidden)
	}
	return grant, nil
}

func addSessionCodeToServices(inst *instance.Instance, services []intent.Service, sessionCode string) {
	for idx := range services {
		// Session codes grant a Cozy session; never include them in external URLs.
		u := parseCozyServiceURL(inst, services[idx].Slug, services[idx].Href)
		if u == nil {
			continue
		}
		query := u.Query()
		query.Set("session_code", sessionCode)
		u.RawQuery = query.Encode()
		services[idx].Href = u.String()
	}
}

func hasCozyService(inst *instance.Instance, services []intent.Service) bool {
	for _, service := range services {
		if parseCozyServiceURL(inst, service.Slug, service.Href) != nil {
			return true
		}
	}
	return false
}

func parseCozyServiceURL(inst *instance.Instance, slug, href string) *url.URL {
	u, err := url.Parse(href)
	if err != nil || u.Host != inst.SubDomain(slug).Host {
		return nil
	}
	return u
}

func getIntent(c echo.Context) error {
	instance := middlewares.GetInstance(c)
	intent := &intent.Intent{}
	id := c.Param("id")
	pdoc, err := middlewares.GetPermission(c)
	if err != nil {
		return echo.NewHTTPError(http.StatusForbidden)
	}
	if err = couchdb.GetDoc(instance, consts.Intents, id, intent); err != nil {
		return wrapIntentsError(err)
	}
	allowed := false
	for _, service := range intent.Services {
		if RequestAppSourceID(pdoc) == consts.Apps+"/"+service.Slug {
			allowed = true
		}
	}
	if !allowed {
		return echo.NewHTTPError(http.StatusForbidden)
	}
	return jsonapi.Data(c, http.StatusOK, newAPIIntent(c, intent, instance), nil)
}

func wrapIntentsError(err error) error {
	if couchdb.IsNotFoundError(err) {
		return jsonapi.NotFound(err)
	}
	return jsonapi.InternalServerError(err)
}

// NewAPIIntent is the intent that the page of its service inlines: without
// the link to the permissions of the client.
func NewAPIIntent(doc *intent.Intent, ins *instance.Instance) *apiIntent {
	api := newAPIIntent(nil, doc, ins)
	api.inlined = true
	return api
}

// Routes sets the routing for the intents service
func Routes(router *echo.Group) {
	router.POST("", createIntent)
	router.GET("/:id", getIntent)
}
