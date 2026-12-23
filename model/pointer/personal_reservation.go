package pointer

import (
	"fmt"
	"strings"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

type personalReservation struct {
	instanceID, document string
	created              *vfs.FileDoc
}

type personalPointerStorage interface {
	CreatePersonalPointer(origin, slug, mime string, dir *vfs.DirDoc, bindingRev, name string, pointer vfs.Pointer) (*vfs.FileDoc, error)
}

func (r *personalReservation) create(inst *instance.Instance, dir *vfs.DirDoc, bindingRev string, it *BatchItem) error {
	if inst.ID() != r.instanceID || it.DocExternalID != r.document || inst.StorageScheme() != config.SchemeFile {
		return errPersonalCreationUncoordinated
	}
	// A rule can cover the new file without matching any ancestor. Restrict
	// this first path to databases containing only design documents. A page
	// that cannot prove this for the entire database is not sufficient.
	for _, dt := range []string{consts.Sharings, consts.Permissions} {
		status, err := couchdb.DBStatus(inst, dt)
		if err != nil || !status.SingleReplica || status.UpdateSeq == "" {
			return errPersonalCreationUncoordinated
		}
		page, err := readPersonalPage(inst, dt, "")
		if err != nil || page.Rows == nil || page.TotalRows != status.DocCount || len(page.Rows) != status.DocCount {
			return errPersonalCreationUncoordinated
		}
		for _, row := range page.Rows {
			if !strings.HasPrefix(row.ID, "_design/") {
				return errPersonalCreationUncoordinated
			}
		}
	}
	if err := inst.MakeVFS(); err != nil {
		return errPersonalEnsureUnavailable
	}
	storage, ok := inst.VFS().(personalPointerStorage)
	if !ok {
		return errPersonalCreationUncoordinated
	}
	identity := vfs.Pointer{ExternalID: r.document, Role: it.Role, AsOf: it.AsOf}
	file, err := storage.CreatePersonalPointer(inst.PageURL("/", nil), docsSlug, docsMIME, dir, bindingRev, it.Name, identity)
	if err != nil {
		return fmt.Errorf("%w: %w", errPersonalEnsureApplication, err)
	}
	if file == nil || file.ID() == "" || file.Rev() == "" {
		return errPersonalEnsureApplication
	}
	r.created = file
	return nil
}
