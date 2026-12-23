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
	CreatePersonalPointer(origin, slug, mime string, dir *vfs.DirDoc, bindingRev, name string, pointer vfs.Pointer, checkPrivacy func() error) (*vfs.FileDoc, error)
}

func (r *personalReservation) create(inst *instance.Instance, dir *vfs.DirDoc, bindingRev string, it *BatchItem) error {
	if inst.ID() != r.instanceID || it.DocExternalID != r.document || inst.StorageScheme() != config.SchemeFile {
		return errPersonalCreationUncoordinated
	}
	if err := checkPersonalPrivacy(inst, dir); err != nil {
		return err
	}
	if err := inst.MakeVFS(); err != nil {
		return errPersonalEnsureUnavailable
	}
	storage, ok := inst.VFS().(personalPointerStorage)
	if !ok {
		return errPersonalCreationUncoordinated
	}
	identity := vfs.Pointer{ExternalID: r.document, Role: it.Role, AsOf: it.AsOf}
	file, err := storage.CreatePersonalPointer(inst.PageURL("/", nil), docsSlug, docsMIME, dir, bindingRev, it.Name, identity, func() error {
		return checkPersonalPrivacy(inst, dir)
	})
	if err != nil {
		return fmt.Errorf("%w: %w", errPersonalEnsureApplication, err)
	}
	if file == nil || file.ID() == "" || file.Rev() == "" {
		return errPersonalEnsureApplication
	}
	r.created = file
	return nil
}

// The integrity reservation keeps Files and the binding stable. Bracket the
// ancestry check with overlapping visibility reads, not a cross-DB transaction.
func checkPersonalPrivacy(inst *instance.Instance, dir *vfs.DirDoc) error {
	doctypes := [...]string{consts.Sharings, consts.Permissions}
	var sequences [len(doctypes)]string
	// A rule can cover the new file without matching any ancestor. Restrict
	// this first path to databases containing only design documents. A page
	// that cannot prove this for the entire database is not sufficient.
	for i, dt := range doctypes {
		status, err := couchdb.DBStatus(inst, dt)
		if err != nil || !status.SingleReplica || status.UpdateSeq == "" {
			return errPersonalCreationUncoordinated
		}
		sequences[i] = status.UpdateSeq
		page, err := readPersonalPage(inst, dt, "")
		if err != nil || page.Rows == nil || page.Offset != 0 || page.TotalRows != status.DocCount || len(page.Rows) != status.DocCount {
			return errPersonalCreationUncoordinated
		}
		for i, row := range page.Rows {
			if !strings.HasPrefix(row.ID, "_design/") || (i > 0 && row.ID <= page.Rows[i-1].ID) {
				return errPersonalCreationUncoordinated
			}
		}
	}
	current, err := privateFolder(inst, dir.ID())
	if err != nil || current == nil || current.Rev() != dir.Rev() {
		return errPersonalCreationUncoordinated
	}
	for i, dt := range doctypes {
		status, err := couchdb.DBStatus(inst, dt)
		if err != nil || !status.SingleReplica || status.UpdateSeq != sequences[i] {
			return errPersonalCreationUncoordinated
		}
	}
	return nil
}
