package publiclinkevents

import (
	"net/http"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/publiclink"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/labstack/echo/v4"
)

// TrackPreparedFile records the intent once the download secret has been created.
// Consuming or reusing the secret must not record another event.
func TrackPreparedFile(c echo.Context, inst *instance.Instance, id string) {
	p, _ := middlewares.GetPermission(c)
	if publiclink.RootID(p) == id {
		Record(c, inst, p, publiclink.Downloaded)
	}
}

// TrackFile records the start of an attachment download for the shared root.
func TrackFile(c echo.Context, inst *instance.Instance, id string) {
	if c.Param("secret") != "" || c.Request().Method != http.MethodGet || c.QueryParam("Dl") != "1" || c.QueryParam("Page") != "" || c.Request().Header.Get("Range") != "" {
		return
	}
	p, _ := middlewares.GetPermission(c)
	if publiclink.RootID(p) == id {
		Record(c, inst, p, publiclink.Downloaded)
	}
}

// TrackArchive accepts exactly one whole shared directory, including an empty one.
func TrackArchive(c echo.Context, inst *instance.Instance, entries []vfs.ArchiveEntry, pages []vfs.Page) {
	p, _ := middlewares.GetPermission(c)
	if c.Request().Method == http.MethodHead || c.Request().Header.Get("Range") != "" || len(pages) != 0 || len(entries) != 1 || entries[0].Dir == nil || publiclink.RootID(p) != entries[0].Dir.ID() {
		return
	}
	Record(c, inst, p, publiclink.Downloaded)
}
