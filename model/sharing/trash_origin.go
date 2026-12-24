package sharing

import (
	"strings"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

func init() {
	vfs.TrashOrigin = trashOrigin
}

// trashOrigin is the place of a folder when something leaves it for the
// trash: in the shared drives the instance owns, or personal. It is empty
// when the place cannot be told.
func trashOrigin(fs vfs.VFS, dirID string) string {
	// As revokeTrashed: the VFS knows the prefix and the domain only.
	inst := &instance.Instance{Prefix: fs.DBPrefix(), Domain: fs.DomainName()}
	roots, err := LoadOwnedDriveRoots(inst)
	if couchdb.IsNoDatabaseError(err) {
		// No sharing on the instance yet: no drive.
		return vfs.TrashedFromPersonal
	}
	if err != nil {
		return ""
	}
	drives, err := roots.DriveIDsContaining(dirID)
	if err != nil {
		return ""
	}
	if len(drives) == 0 {
		return vfs.TrashedFromPersonal
	}
	return vfs.TrashedFromDrive + strings.Join(drives, ",")
}
