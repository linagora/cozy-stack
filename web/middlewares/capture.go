package middlewares

import (
	"strings"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/labstack/echo/v4"
)

// RecordWrite gives the event of a write that the request has just made. Like
// OriginFromReq, it gives nothing when the request has no actor.
func RecordWrite(c echo.Context, action capture.Action, item capture.Item) {
	if origin := OriginFromReq(c); origin != nil {
		capture.Record(GetInstance(c), capture.Event{Action: action, Item: item, Origin: *origin})
	}
}

// OriginFromReq returns who makes the request, and the sharing or the link it
// goes through. It returns nil when the request has no actor. It must be called
// once the permission of the request has been checked, and after the shared
// drive proxy has swapped the instance.
func OriginFromReq(c echo.Context) *capture.Origin {
	pdoc, err := GetPermission(c)
	if err != nil {
		return nil
	}
	actor, ok := GetActor(c)
	if !ok {
		return nil
	}
	origin := &capture.Origin{
		Actor: captureActor(c, GetInstance(c), pdoc, actor),
		Via:   captureVia(pdoc),
	}
	// Kept through the shared drive proxy of the same stack, where the actor
	// comes from the instance of the member.
	if attribution, _ := RequestAttribution(c); attribution == ActorNonPerson {
		origin.Actor.Service = true
	}
	return origin
}

// OriginFromLink returns who opens the public page of a link, which is served
// without checking a permission.
func OriginFromLink(c echo.Context, link *permission.Permission) capture.Origin {
	return capture.Origin{Actor: captureVisitor(c, GetInstance(c)), Via: captureVia(link)}
}

// CaptureActorFromMember returns the actor of an event for a member of a sharing,
// as its owner knows them: the public name, which the member chooses, is used
// only when the owner has no name for them. Every field comes from the member,
// never from the request, which a proxy can make on behalf of the member.
func CaptureActorFromMember(member *sharing.Member) capture.Actor {
	return capture.Actor{
		Name:   member.PrimaryName(),
		Email:  member.Email,
		Domain: member.InstanceHost(),
	}
}

func captureActor(c echo.Context, inst *instance.Instance, pdoc *permission.Permission, actor *Actor) capture.Actor {
	member := GetShareMember(c)
	// The shared drive proxy keeps the actor of the first token, who is anonymous
	// for a link of the member: the drive code names its member all the same.
	if member != nil && pdoc.Type == permission.TypeShareInteract {
		return CaptureActorFromMember(member)
	}
	if actor.Kind == vfs.TrashedByKindAnonymousShare {
		return captureVisitor(c, inst)
	}
	if member != nil {
		return CaptureActorFromMember(member)
	}
	if actor.Domain == inst.Domain {
		// The name of the owner is a read of the settings: a consumer that
		// needs it reads it from the instance it is given.
		return capture.Actor{Domain: inst.Domain, Owner: true}
	}
	return capture.Actor{Name: actor.DisplayName(), Domain: actor.Domain}
}

func captureVisitor(c echo.Context, inst *instance.Instance) capture.Actor {
	// The owner can open their own link: only their session tells.
	if sess, ok := GetSession(c); ok && sess.BelongsTo(inst) {
		return capture.Actor{Domain: inst.Domain, Owner: true}
	}
	return capture.Actor{Anonymous: true}
}

func captureVia(pdoc *permission.Permission) capture.Via {
	switch pdoc.Type {
	case permission.TypeShareByLink:
		return capture.Via{Type: capture.ViaLink, ID: pdoc.ID()}
	case permission.TypeShareInteract, permission.TypeSharePreview:
		id := strings.TrimPrefix(pdoc.SourceID, consts.Sharings+"/")
		return capture.Via{Type: capture.ViaSharing, ID: id}
	default:
		return capture.Via{}
	}
}
