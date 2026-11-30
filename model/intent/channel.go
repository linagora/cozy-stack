package intent

import (
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/app"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

// ChannelKind is the kind of the io.cozy.intents documents that are intent
// channels (intents V2). The V1 intents have no kind.
const ChannelKind = "channel"

// ErrNoService is returned when no installed app serves the action and type
// of a channel.
var ErrNoService = errors.New("No installed app serves this intent")

// ErrNoIntentsHost is returned when installed apps serve the action and type
// of a channel, but none of them declares an intents host: the caller may
// fall back to a V1 intent.
var ErrNoIntentsHost = errors.New("No installed app serves this intent through an intents host")

// ChannelIntent is an action and a type the service of a channel serves
type ChannelIntent struct {
	Action string `json:"action"`
	Type   string `json:"type"`
}

// Channel is the live link between one client page and the intents host of
// one service app. It is stored in the io.cozy.intents doctype, with a
// "channel" kind, and has no record of the intents it carries.
type Channel struct {
	CID       string    `json:"_id,omitempty"`
	CRev      string    `json:"_rev,omitempty"`
	Kind      string    `json:"kind"`
	Client    string    `json:"client"`
	Service   Service   `json:"service"`
	CreatedAt time.Time `json:"created_at"`
	// Intents are every action and type the manifest of the service declares
	Intents []ChannelIntent `json:"intents"`
}

// ID is used to implement the couchdb.Doc interface
func (ch *Channel) ID() string { return ch.CID }

// Rev is used to implement the couchdb.Doc interface
func (ch *Channel) Rev() string { return ch.CRev }

// DocType is used to implement the couchdb.Doc interface
func (ch *Channel) DocType() string { return consts.Intents }

// Clone implements couchdb.Doc
func (ch *Channel) Clone() couchdb.Doc {
	cloned := *ch
	cloned.Intents = make([]ChannelIntent, len(ch.Intents))
	copy(cloned.Intents, ch.Intents)
	return &cloned
}

// SetID is used to implement the couchdb.Doc interface
func (ch *Channel) SetID(id string) { ch.CID = id }

// SetRev is used to implement the couchdb.Doc interface
func (ch *Channel) SetRev(rev string) { ch.CRev = rev }

// IsChannel tells if a document of io.cozy.intents is an intent channel
func (ch *Channel) IsChannel() bool { return ch.Kind == ChannelKind }

// NewChannel resolves the app serving the action and type through its
// intents host, as a V1 intent is resolved, and stores the channel. The href
// of the service has no query: the caller adds it with HostHref.
//
// When no installed app serves the intent, it returns ErrNoService with the
// apps of the registries that would. When apps serve it but none through an
// intents host, it returns ErrNoIntentsHost.
func NewChannel(inst *instance.Instance, client, action, typ string) (*Channel, []AvailableApp, error) {
	manifests, _, err := app.ListWebappsWithPagination(inst, 0, "")
	if err != nil {
		return nil, nil, err
	}
	var service *app.WebappManifest
	found := false
	for _, man := range manifests {
		if man.FindIntent(action, typ) == nil {
			continue
		}
		found = true
		// An intents host served outside the cozy domain cannot have its
		// channel inlined: not supported yet
		if man.IntentsHost() == "" || app.ExternalServiceURL(inst, man.Slug()) != nil {
			continue
		}
		service = man
		break
	}
	if service == nil {
		if found {
			return nil, nil, ErrNoIntentsHost
		}
		// The registries are only queried when nothing is installed, as V1
		v1 := &Intent{Action: action, Type: typ}
		if err := v1.FillAvailableWebapps(inst); err != nil {
			return nil, nil, err
		}
		return nil, v1.AvailableApps, ErrNoService
	}

	base := inst.SubDomain(service.Slug())
	ch := &Channel{
		Kind:      ChannelKind,
		Client:    client,
		Service:   Service{Slug: service.Slug(), Href: hostHref(*base, service.IntentsHost())},
		CreatedAt: time.Now().UTC(),
		Intents:   declaredIntents(service),
	}
	if err := couchdb.CreateDoc(inst, ch); err != nil {
		return nil, nil, err
	}
	return ch, nil, nil
}

// HostHref is the URL of the intents host for the channel of this id
func (ch *Channel) HostHref(id string) string {
	u, err := url.Parse(ch.Service.Href)
	if err != nil {
		return ""
	}
	query := u.Query()
	query.Set("channel", id)
	u.RawQuery = query.Encode()
	return u.String()
}

func hostHref(base url.URL, host string) string {
	targetPath, fragment, _ := strings.Cut(host, "#")
	if !strings.HasPrefix(targetPath, "/") {
		targetPath = "/" + targetPath
	}
	base.Path = targetPath
	base.RawQuery = ""
	base.Fragment = fragment
	return base.String()
}

func declaredIntents(man *app.WebappManifest) []ChannelIntent {
	intents := []ChannelIntent{}
	for _, declared := range man.Intents() {
		for _, typ := range declared.Types {
			intents = append(intents, ChannelIntent{Action: declared.Action, Type: typ})
		}
	}
	return intents
}

var _ couchdb.Doc = (*Channel)(nil)
