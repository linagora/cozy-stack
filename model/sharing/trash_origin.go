package sharing

import (
	"strings"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/prefixer"
)

func init() {
	vfs.TrashOrigin = trashOrigin
}

// traceInstance is the instance of a VFS, as far as the VFS knows it: its
// prefix, its domain, and its CouchDB cluster, where its sharings are.
func traceInstance(db prefixer.Prefixer) *instance.Instance {
	return &instance.Instance{Prefix: db.DBPrefix(), Domain: db.DomainName(), CouchCluster: db.DBCluster()}
}

// trashOrigin is the place of a folder when something leaves it for the
// trash: in the shared drives the instance owns, or personal. It is empty
// when the place cannot be told.
func trashOrigin(fs vfs.VFS, dirID string) string {
	roots, err := LoadOwnedDriveRoots(traceInstance(fs))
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
