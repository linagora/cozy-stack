package files

import (
	"encoding/json"
	"errors"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/cozy/cozy-stack/web/publiclinkevents"
	"github.com/labstack/echo/v4"
)

// reader is who reads a file or a folder. It is kept with the secret of a
// temporary link, which is used without a token.
type reader struct {
	Origin capture.Origin
	// LinkRoot tells that the item is what the link shares: its public page has
	// already given it as opened.
	LinkRoot bool
}

// RecordRead gives the event of a read that the request makes, once its
// permission has been checked. It gives nothing for the desktop client, which
// reads files that nobody asked for.
func RecordRead(c echo.Context, action capture.Action, item capture.Item) {
	readerFromReq(c, item.ID).record(middlewares.GetInstance(c), action, item)
}

func readerFromReq(c echo.Context, itemID string) *reader {
	origin := middlewares.OriginFromReq(c)
	if origin == nil {
		return nil
	}
	if actor, ok := middlewares.GetActor(c); ok && actor.Desktop {
		return nil
	}
	pdoc, err := middlewares.GetPermission(c)
	if err != nil {
		return nil
	}
	return &reader{Origin: *origin, LinkRoot: publiclinkevents.RootID(pdoc) == itemID}
}

func (r *reader) record(inst *instance.Instance, action capture.Action, item capture.Item) {
	if r == nil || r.LinkRoot && action == capture.Opened {
		return
	}
	capture.Record(inst, capture.Event{Action: action, Item: item, Origin: r.Origin})
}

// recordContentRead gives the event of a content about to be sent. Dl=1 is what
// the client says of its request.
func recordContentRead(c echo.Context, inst *instance.Instance, file *vfs.FileDoc) {
	if !startsContentRead(c) {
		return
	}
	action := capture.Opened
	if c.QueryParam("Dl") == "1" {
		action = capture.Downloaded
	}
	if secret := c.Param("secret"); secret != "" {
		rememberedReader(inst, secret).record(inst, action, capture.FileItem(file))
		return
	}
	RecordRead(c, action, capture.FileItem(file))
}

// recordArchive gives one event per file or folder asked for, whatever a folder
// holds and however many pages of a file are taken.
func recordArchive(c echo.Context, entries []vfs.ArchiveEntry) {
	seen := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		item := capture.ItemOf(entry.Dir, entry.File)
		if _, ok := seen[item.ID]; ok {
			continue
		}
		seen[item.ID] = struct{}{}
		RecordRead(c, capture.Downloaded, item)
	}
}

// rememberReader keeps who asks for a temporary link: the event is given when
// the link is used, by a request that names nobody. Nothing is kept for the
// owner. The secret must not be logged.
func rememberReader(c echo.Context, inst *instance.Instance, secret, fileID string) {
	r := readerFromReq(c, fileID)
	if r == nil || r.Origin.Actor.Owner {
		return
	}
	data, err := json.Marshal(r)
	if err == nil {
		err = vfs.GetStore().SetFileReader(inst, secret, data)
	}
	if err != nil {
		inst.Logger().WithNamespace("capture").
			Warnf("Cannot keep who asks for a temporary link: %s", err)
	}
}

func rememberedReader(inst *instance.Instance, secret string) *reader {
	data, err := vfs.GetStore().GetFileReader(inst, secret)
	if errors.Is(err, vfs.ErrWrongToken) {
		return nil
	}
	var r reader
	if err == nil {
		err = json.Unmarshal(data, &r)
	}
	if err != nil {
		inst.Logger().WithNamespace("capture").
			Warnf("Cannot find who asked for a temporary link: %s", err)
		return nil
	}
	return &r
}
