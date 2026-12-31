package middlewares

import (
	"errors"
	"strings"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/oauth"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/labstack/echo/v4"
)

const contextRequestActor = "request_actor"

// DriveActorHeader is set by the stack of a member on the requests it makes
// with their drive code, to tell the owner's stack who acts: the
// RequestAttribution of the request on the member's instance.
const DriveActorHeader = "X-Cozy-Drive-Actor"

// ActorOrigin classifies a request for attribution, not for authorization.
type ActorOrigin string

const (
	ActorUnknown   ActorOrigin = ""
	ActorOwner     ActorOrigin = "owner"
	ActorMember    ActorOrigin = "member"
	ActorLink      ActorOrigin = "link"
	ActorNonPerson ActorOrigin = "non-person"
)

// Actor describes the authenticated actor associated with the current request.
type Actor struct {
	Kind string
	// displayName is the name shown for the actor, given by DisplayName: for the
	// owner of the instance, it is only read from the settings when needed.
	displayName string
	Domain      string
	// Instance is the actor's instance when it lives on this stack: the
	// request instance for its owner's tokens, the instance of a sharing
	// member who has accepted the sharing. It is nil for an anonymous actor,
	// a member on another stack, or a member who has not accepted yet (the
	// Cozy URL then comes from the sharer's contacts).
	Instance *instance.Instance
	// Person tells that the original token of the request stands for a
	// person: a session-bound app token, the flagship app, an OAuth client of
	// the desktop kind, a sharing member's share-interact code, or their
	// share-preview code once they have accepted the sharing. It is computed
	// when the actor is first resolved, so it is kept when the shared drive
	// proxy swaps the token of the request.
	Person bool
	// Flagship tells that the original token of the request is the flagship
	// app's: a certified OAuth client, or the "*" scope granted to the flagship
	// app when its context skips the certification. Like Person, it is computed
	// when the actor is first resolved, so it survives the token swap of the
	// shared drive proxy: a consumer must read it rather than inspect the token
	// of the request, which the proxy has replaced with the sharing key. It is
	// false for every other actor.
	Flagship bool

	// origin is relative to the instance that resolved the actor. Use
	// RequestAttribution to read it relative to the instance serving the request.
	origin ActorOrigin

	// unreadNameOf is the instance whose public name is the displayName, read
	// by DisplayName the first time it is asked.
	unreadNameOf *instance.Instance
}

// DisplayName returns the display name of the actor. For the owner of the instance,
// it reads the public name of the settings once: few requests need it (a
// trash), and reading it for each request cost a CouchDB GET. Like the echo
// context that holds the actor, it is for the goroutine of the request only.
func (a *Actor) DisplayName() string {
	if a.unreadNameOf != nil {
		inst := a.unreadNameOf
		a.unreadNameOf = nil
		displayName, err := inst.SettingsPublicName()
		if err != nil || displayName == "" {
			displayName = inst.Domain
		}
		a.displayName = displayName
	}
	return a.displayName
}

// GetActor returns the actor associated with the request context. It can name
// the member whose token a shared-drive proxy uses without identifying who
// made the original request. Use RequestAttribution to attribute an event.
func GetActor(c echo.Context) (*Actor, bool) {
	v := c.Get(contextRequestActor)
	if v != nil {
		actor, ok := v.(*Actor)
		return actor, ok && actor != nil
	}
	return nil, false
}

// RequestAttribution returns the original actor's origin relative to the
// instance serving the request, and a domain only for an identified person.
// On the routes of a drive, a drive token alone yields ActorUnknown, even when
// GetActor names a member: DriveActorHeader tells who acts.
func RequestAttribution(c echo.Context) (ActorOrigin, string) {
	actor, ok := GetActor(c)
	if !ok {
		return ActorUnknown, ""
	}
	switch actor.origin {
	case ActorOwner:
		inst, ok := GetInstanceSafe(c)
		if !ok || inst == nil || inst.Domain == "" {
			return ActorUnknown, ""
		}
		if actor.Domain != inst.Domain {
			return ActorMember, actor.Domain
		}
		return ActorOwner, actor.Domain
	case ActorMember:
		return ActorMember, actor.Domain
	default:
		return actor.origin, ""
	}
}

// SetActor stores the current request actor in the context.
func SetActor(c echo.Context, actor *Actor) {
	c.Set(contextRequestActor, actor)
}

// ResolveRequestActor derives the request actor from the resolved permission.
// It must follow the ParseJWT call that gave this permission: a share code
// gets its member from what ParseJWT kept in the context.
func ResolveRequestActor(c echo.Context, inst *instance.Instance, pdoc *permission.Permission) error {
	if pdoc == nil {
		SetActor(c, nil)
		return nil
	}

	switch pdoc.Type {
	case permission.TypeOauth, permission.TypeCLI, permission.TypeWebapp, permission.TypeKonnector:
		actor := actorFromInstance(inst)
		actor.Person = isPersonToken(c, pdoc)
		actor.Flagship = isFlagshipToken(c, pdoc)
		if !actor.Person {
			actor.origin = ActorNonPerson
		} else if inst.Domain != "" && !inst.IsOrganizationInstance() {
			actor.origin = ActorOwner
		}
		SetActor(c, actor)
		return nil

	case permission.TypeShareInteract:
		if _, ok := GetActor(c); ok {
			return nil
		}

		codeMember := getShareCodeMember(c)
		member := codeMember.Member
		actor := actorFromMember(inst, member)
		if member != nil && member.Status == sharing.MemberStatusReady && actor.Domain != "" {
			actor.origin = ActorMember
			if codeMember.Drive {
				actor.origin = driveCodeOrigin(c)
			}
		}
		SetActor(c, actor)
		return nil

	case permission.TypeSharePreview:
		member := GetShareMember(c)
		// A preview code stands for its member only once they have accepted
		// the sharing.
		if member == nil || member.Status != sharing.MemberStatusReady {
			SetActor(c, anonymousShareActor())
			return nil
		}

		actor := actorFromMember(inst, member)
		if actor.Domain != "" {
			actor.origin = ActorMember
		}
		SetActor(c, actor)
		return nil

	case permission.TypeShareByLink:
		actor := anonymousShareActor()
		actor.origin = ActorLink
		SetActor(c, actor)
		return nil

	case permission.TypeRegister:
		SetActor(c, nil)
		return nil

	default:
		SetActor(c, nil)
		return nil
	}
}

// driveCodeOrigin tells who acts with the drive code of a member. On the routes
// of a drive, it is the stack of the member that sends the code, for anyone
// it lets in. On the other routes, it is the code that opening a file gave.
func driveCodeOrigin(c echo.Context) ActorOrigin {
	if !strings.HasPrefix(c.Request().URL.Path, "/sharings/drives/") {
		return ActorMember
	}
	switch origin := ActorOrigin(c.Request().Header.Get(DriveActorHeader)); origin {
	case ActorOwner:
		return ActorMember
	case ActorLink, ActorNonPerson:
		return origin
	default:
		return ActorUnknown
	}
}

func actorFromInstance(inst *instance.Instance) *Actor {
	return &Actor{
		Kind:         vfs.TrashedByKindMember,
		Domain:       inst.Domain,
		Instance:     inst,
		unreadNameOf: inst,
	}
}

// isPersonToken tells if a token of the instance owner stands for the user,
// and not for a konnector, a service or the CLI.
func isPersonToken(c echo.Context, pdoc *permission.Permission) bool {
	switch pdoc.Type {
	case permission.TypeWebapp:
		// A session-bound app token is the user in their browser; an app token
		// with no session is a service token.
		claims, ok := c.Get("claims").(permission.Claims)
		return ok && claims.SessionID != ""

	case permission.TypeOauth:
		// The flagship app and cozy-desktop act for their user. The desktop kind
		// is declared by the client itself: any client declaring it counts.
		if client, ok := pdoc.Client.(*oauth.Client); ok &&
			(client.Flagship || client.ClientKind == "desktop") {
			return true
		}
		// Only the flagship app asks for the "*" scope: it is not certified
		// when its context skips the certification, where the stack grants
		// that scope to any OAuth client sending a PKCE challenge.
		claims, ok := c.Get("claims").(permission.Claims)
		return ok && claims.Scope == "*"

	default:
		return false
	}
}

// isFlagshipToken tells if a token is the flagship app's: a certified OAuth
// client, or the "*" scope granted to any OAuth client sending a PKCE
// challenge in a context that skips the certification. It is a property of the
// token alone, so it is the same for every request of the flagship app. It is
// the subset of isPersonToken that excludes cozy-desktop and session tokens.
func isFlagshipToken(c echo.Context, pdoc *permission.Permission) bool {
	if pdoc.Type != permission.TypeOauth {
		return false
	}
	if client, ok := pdoc.Client.(*oauth.Client); ok && client.Flagship {
		return true
	}
	claims, ok := c.Get("claims").(permission.Claims)
	return ok && claims.Scope == "*"
}

func actorFromMember(inst *instance.Instance, member *sharing.Member) *Actor {
	if member == nil {
		return nil
	}
	displayName := member.PublicName
	if displayName == "" {
		displayName = member.PrimaryName()
	}
	actor := &Actor{
		Kind:        vfs.TrashedByKindMember,
		displayName: displayName,
		Domain:      member.InstanceHost(),
		Person:      true,
	}
	if actor.Domain != "" {
		if local := memberInstance(inst, actor.Domain); local != nil {
			actor.Domain = local.Domain
			if member.Status == sharing.MemberStatusReady {
				actor.Instance = local
			}
		}
	}
	return actor
}

// memberInstance returns the instance of a sharing member when it lives on
// this stack, or nil. A member on another stack is expected and silent.
func memberInstance(inst *instance.Instance, domain string) *instance.Instance {
	found, err := lifecycle.GetInstance(domain)
	if err == nil {
		return found
	}
	if !errors.Is(err, instance.ErrNotFound) && !errors.Is(err, instance.ErrIllegalDomain) {
		inst.Logger().WithNamespace("actor").
			Warnf("Cannot load the instance of member %s: %s", domain, err)
	}
	return nil
}

func anonymousShareActor() *Actor {
	return &Actor{Kind: vfs.TrashedByKindAnonymousShare}
}
