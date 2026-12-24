package files

import (
	"strings"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/pointer"
	"github.com/cozy/cozy-stack/model/recents"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/labstack/echo/v4"
)

// RecordActivity captures a personal activity on a file or a folder for the
// person behind the request. It must be called after the successful write, with
// the item as written, the other one being nil. The row write is best-effort: a
// failed write is a lost activity (accepted for a recents list) and never fails
// the request.
func RecordActivity(c echo.Context, dir *vfs.DirDoc, file *vfs.FileDoc, kind recents.Kind) {
	if actor := ActorInstance(c); actor != nil {
		RecordActivityFor(actor, middlewares.GetInstance(c), dir, file, kind)
	}
}

// RecordActivityFor is RecordActivity for a caller that already knows the
// person: the actor, and the holder of the item. On an item of another
// instance, it records nothing when no drive gives the item to the actor.
func RecordActivityFor(actor, holder *instance.Instance, dir *vfs.DirDoc, file *vfs.FileDoc, kind recents.Kind) {
	inDrive := false
	if actor.Domain != holder.Domain {
		// recents.RecordActivity checks it too, but only after the drives have
		// been searched for nothing on every write of a shared drive.
		if !recents.Enabled(actor) {
			return
		}
		var err error
		inDrive, err = sharing.InDrive(actor, holder, dir, file)
		if err != nil {
			holder.Logger().WithNamespace("recents").
				Warnf("Cannot find the drive of an activity of %s: %s", actor.Domain, err)
			return
		}
		if !inDrive {
			return
		}
	}
	if err := recents.RecordActivity(actor, holder, dir, file, kind, inDrive); err != nil {
		holder.Logger().WithNamespace("recents").
			Warnf("Cannot record an activity of %s: %s", actor.Domain, err)
	}
}

// ActorInstance returns the instance of the person behind the request, as
// resolved by the actor middleware. It returns nil when the request is not a
// person (konnector, service token, other OAuth client, CLI, anonymous share by
// link, background worker), when the member has not accepted the sharing yet, or
// when the member's instance is not on this stack: those record no activity.
func ActorInstance(c echo.Context) *instance.Instance {
	// The actor is resolved along with the permission of the request.
	if _, err := middlewares.GetPermission(c); err != nil {
		return nil
	}
	actor, ok := middlewares.GetActor(c)
	if !ok || !actor.Person {
		return nil
	}
	return actor.Instance
}

// recordEdit records an edit of the person on the item a handler has just
// written, the other one being nil, unless the write is an automatic one.
func recordEdit(c echo.Context, dir *vfs.DirDoc, file *vfs.FileDoc) {
	if !isAutomaticWrite(c, file) {
		RecordActivity(c, dir, file, recents.KindEdit)
	}
}

// recordWrite gives the event of the file uploaded or the folder created by a
// handler, the other one being nil. An automatic write of the owner gives none:
// anyone else could send the metadata of a backup to hide what they write.
func recordWrite(c echo.Context, action capture.Action, dir *vfs.DirDoc, file *vfs.FileDoc) {
	origin := middlewares.OriginFromReq(c)
	if origin == nil || origin.Actor.Owner && isAutomaticWrite(c, file) {
		return
	}
	e := capture.Event{Action: action, Origin: *origin}
	if file != nil {
		e.Item = capture.FileItem(file)
	} else {
		e.Item = capture.DirItem(dir)
	}
	capture.Record(middlewares.GetInstance(c), e)
}

// recordRename gives the event of a pointer renamed within its folder, as for
// a shared drive: the app of its document takes the name as its title.
func recordRename(c echo.Context, old, file *vfs.FileDoc) {
	if pointer.RenamedInItsFolder(old, file) {
		middlewares.RecordRename(c, capture.FileItem(file), capture.FileItem(old))
	}
}

// recordOverwrite gives the event of a new content, and nothing when the
// content is the same.
func recordOverwrite(c echo.Context, newdoc, olddoc *vfs.FileDoc) {
	if !newdoc.SameContent(olddoc) {
		recordWrite(c, capture.Updated, nil, newdoc)
	}
}

// backupDeviceIDsKey is the metadata the flagship app sets on the files and
// the device folder of a photo backup.
const backupDeviceIDsKey = "backupDeviceIds"

// isAutomaticWrite tells whether a write is performed by the flagship app on
// its own rather than by the person: the photo backup, the konnector
// destination folders, the konnector traces and the support logs. An upload or
// an edit the person makes from the app (OS share sheet) is a write like any
// other. file is nil for a folder: the flagship app writes folders only for its
// own automatic creations, a folder the person creates or restores goes through
// the Drive webview session.
func isAutomaticWrite(c echo.Context, file *vfs.FileDoc) bool {
	if file != nil {
		if _, ok := file.Metadata[backupDeviceIDsKey]; ok {
			return true
		}
	}
	if actor, ok := middlewares.GetActor(c); !ok || !actor.Flagship {
		return false
	}
	if file == nil {
		return true
	}
	fpath, err := file.Path(middlewares.GetInstance(c).VFS())
	if err != nil {
		return false
	}
	return strings.HasPrefix(fpath, "/Settings/Logs/") ||
		strings.HasPrefix(fpath, "/Settings/AALogs/")
}
