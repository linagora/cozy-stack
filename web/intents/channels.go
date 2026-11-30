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
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/jsonapi"
	"github.com/cozy/cozy-stack/web/auth"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/labstack/echo/v4"
)

// Error codes of POST /intents/channels, read by the clients
const (
	// No installed app serves the intent: the error lists in its meta the
	// apps of the registries that would
	codeNoService = "no_service"
	// Installed apps serve the intent, none through an intents host: the
	// caller may fall back to a V1 intent
	codeNoIntentsHost = "no_intents_host"
)

type channelRequest struct {
	Action string `json:"action"`
	Type   string `json:"type"`
}

type apiChannel struct {
	// id is kept apart: jsonapi.MarshalObject empties the one of the doc
	// while it marshals the attributes, which need it for the href
	id          string
	doc         *intent.Channel
	ins         *instance.Instance
	sessionCode string
}

// apiChannelAttributes are the attributes of a channel in the JSON-API
type apiChannelAttributes struct {
	// Client is the URL of the client app (it is used for postMessage)
	Client string `json:"client"`
	// ClientSlug is the slug of the client app
	ClientSlug string `json:"clientSlug"`
	// Service is the app serving the channel, with the href of its host
	Service intent.Service `json:"service"`
	// Intents are every action and type the service app declares
	Intents []intent.ChannelIntent `json:"intents"`
	// FrameAncestors are the origins that may frame the host
	FrameAncestors []string `json:"frameAncestors,omitempty"`
}

func (a *apiChannel) ID() string                             { return a.doc.ID() }
func (a *apiChannel) Rev() string                            { return a.doc.Rev() }
func (a *apiChannel) DocType() string                        { return consts.Intents }
func (a *apiChannel) Clone() couchdb.Doc                     { return a }
func (a *apiChannel) SetID(id string)                        { a.doc.SetID(id) }
func (a *apiChannel) SetRev(rev string)                      { a.doc.SetRev(rev) }
func (a *apiChannel) Relationships() jsonapi.RelationshipMap { return nil }
func (a *apiChannel) Included() []jsonapi.Object             { return nil }
func (a *apiChannel) Links() *jsonapi.LinksList              { return nil }

func (a *apiChannel) MarshalJSON() ([]byte, error) {
	attrs := apiChannelAttributes{
		Service: intent.Service{Slug: a.doc.Service.Slug, Href: a.doc.HostHref(a.id)},
		Intents: a.doc.Intents,
	}
	if slug, ok := strings.CutPrefix(a.doc.Client, consts.Apps+"/"); ok {
		attrs.ClientSlug = slug
		attrs.Client = app.ResolveClientURL(a.ins, slug)
		attrs.FrameAncestors = app.FrameAncestorOrigins(attrs.Client, app.DefaultClientURL(a.ins, slug))
	}
	if a.sessionCode != "" {
		if u, err := url.Parse(attrs.Service.Href); err == nil {
			query := u.Query()
			query.Set("session_code", a.sessionCode)
			u.RawQuery = query.Encode()
			attrs.Service.Href = u.String()
		}
	}
	return json.Marshal(attrs)
}

// NewAPIChannel returns the JSON-API object of a channel, as it is inlined in
// the page of the intents host
func NewAPIChannel(doc *intent.Channel, ins *instance.Instance) jsonapi.Object {
	return &apiChannel{id: doc.ID(), doc: doc, ins: ins}
}

// createChannel opens an intent channel: it resolves the app serving the
// action and type through its intents host, as POST /intents does for a V1
// intent, and returns the href of that host with every action and type the
// app serves.
func createChannel(c echo.Context) error {
	inst := middlewares.GetInstance(c)
	// A flagship or app token-exchange token always gets a session code: the
	// host may be loaded in a context without the cookies of the cozy
	grant, eligible := auth.AuthorizeSessionCodeToken(c, inst)
	if grant.Permission == nil {
		return echo.NewHTTPError(http.StatusForbidden)
	}
	var req channelRequest
	if _, err := jsonapi.Bind(c.Request().Body, &req); err != nil {
		return jsonapi.BadRequest(err)
	}
	if req.Action == "" {
		return jsonapi.InvalidParameter("action", errors.New("Action is missing"))
	}
	if req.Type == "" {
		return jsonapi.InvalidParameter("type", errors.New("Type is missing"))
	}

	client := RequestAppSourceID(grant.Permission)
	ch, available, err := intent.NewChannel(inst, client, req.Action, req.Type)
	switch {
	case errors.Is(err, intent.ErrNoService):
		return c.JSON(http.StatusNotFound, echo.Map{
			"errors": []echo.Map{{
				"status": "404",
				"title":  "Not Found",
				"code":   codeNoService,
				"detail": err.Error(),
				"meta":   echo.Map{"availableApps": available},
			}},
		})
	case errors.Is(err, intent.ErrNoIntentsHost):
		e := jsonapi.NewError(http.StatusNotFound, err.Error())
		e.Code = codeNoIntentsHost
		return e
	case err != nil:
		return wrapIntentsError(err)
	}

	sessionCode := ""
	if eligible && grant.Source != "" {
		sessionCode, err = auth.MintSessionCode(c, inst, grant.Source)
		if err != nil {
			return jsonapi.InternalServerError(err)
		}
	}
	api := &apiChannel{id: ch.ID(), doc: ch, ins: inst, sessionCode: sessionCode}
	return jsonapi.Data(c, http.StatusCreated, api, nil)
}

// GetChannelForHost loads a channel for the page of its intents host: the
// channel must exist, be served by the app slug and have a webapp client.
func GetChannelForHost(inst *instance.Instance, slug, channelID string) (*intent.Channel, string, bool) {
	ch := &intent.Channel{}
	if err := couchdb.GetDoc(inst, consts.Intents, channelID, ch); err != nil {
		return nil, "", false
	}
	if !ch.IsChannel() || ch.Service.Slug != slug {
		return nil, "", false
	}
	clientSlug, ok := strings.CutPrefix(ch.Client, consts.Apps+"/")
	if !ok || clientSlug == "" {
		return nil, "", false
	}
	return ch, clientSlug, true
}
