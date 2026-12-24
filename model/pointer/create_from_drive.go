package pointer

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/gofrs/uuid/v5"
)

// isCreationFromDrive matches the ensure a side service sends when a person
// creates a document from a folder of Drive: the folder, the proof Docs gave
// for it, and for a shared drive of another instance, the member who created
// it and where the pointer goes if the drive refuses her.
func isCreationFromDrive(it *BatchItem) bool {
	return it.Op == OpEnsure && it.DirID != "" && it.Proof != "" && it.FileID == "" && it.Scope == "" &&
		!it.OnlyIfExists && (it.Trashed == nil || !*it.Trashed) && len(it.Wanted) == 0 &&
		validRole(it.Role) && len(it.DocExternalID) <= maxExternalID
}

// applyCreationFromDrive creates the pointer of a document created from a
// folder of Drive, in that folder, and tells the side service with the proof
// of the command. A folder that is gone, or a shared drive the member may not
// write to, sends the pointer to the folder of the app on the fallback
// instance. Without a fallback, a folder that is gone sends it to the folder
// of the app, and a refused member refuses the item. A pointer already there,
// on a redelivery, changes nothing and is not told again.
func (r *batchRun) applyCreationFromDrive(inst *instance.Instance, b *Batch, it *BatchItem) error {
	refused, err := r.createInFolder(inst, b, it)
	if err != nil || !refused {
		return err
	}
	if it.FallbackDestination == nil {
		return fmt.Errorf("%w: no folder the member may write to (gone, or in a drive that refuses her)", errDefinitive)
	}
	return r.createInFallback(b, it)
}

// createInFolder creates the pointer in the folder of the creation, or in the
// folder of the app when it is gone. It tells when the folder refuses the
// member, or is gone and a fallback is given.
func (r *batchRun) createInFolder(inst *instance.Instance, b *Batch, it *BatchItem) (bool, error) {
	slug, err := r.pointerApp(inst, b.Mime)
	if err != nil {
		return false, err
	}
	mu := config.Lock().LongOperation(inst, "pointers")
	if err := mu.Lock(); err != nil {
		return false, err
	}
	defer mu.Unlock()

	resolver, err := r.resolver(inst)
	if err != nil {
		return false, err
	}
	dir, drive, err := creationFolder(inst, resolver, it)
	if err != nil {
		return false, err
	}
	if dir == nil && (it.FallbackDestination != nil || it.MemberHost != "") {
		return true, nil
	}
	if drive != nil {
		// The document is new: a file with the ID drawn from it and the drive
		// is its pointer, wherever a person put it since, or in the trash.
		mime, _ := vfs.ExtractMimeAndClass(b.Mime)
		id := uuid.NewV5(pointerNamespace, mime+"\x00"+it.DocExternalID+"\x00"+drive.SID).String()
		var file vfs.FileDoc
		if err := couchdb.GetDoc(inst, consts.Files, id, &file); !couchdb.IsNotFoundError(err) {
			if err == nil && !matchesTrustedDocument(&file, mime, it.DocExternalID) {
				inst.Logger().WithNamespace("pointer").
					Warnf("creation in drive %s not done: file %s holds the ID of its pointer", drive.SID, id)
			}
			return false, err
		}
		doc, err := writePointer(inst, b, it, dir, id, func() (bool, error) { return true, nil })
		if err != nil || doc == nil {
			return false, err
		}
		return false, pushCreatedEvent(inst, doc, b.App, it.Proof, drive)
	}
	return false, createPersonalFromDrive(inst, resolver, b, it, slug, dir)
}

// createInFallback creates the pointer on the fallback instance, the one of
// the person, in the folder of the app.
func (r *batchRun) createInFallback(b *Batch, it *BatchItem) error {
	inst, err := lifecycle.GetInstance(it.FallbackDestination.Instance)
	if errors.Is(err, instance.ErrNotFound) || errors.Is(err, instance.ErrIllegalDomain) {
		return fmt.Errorf("%w: unknown fallback instance", errDefinitive)
	}
	if err != nil {
		return err
	}
	if inst.Blocked || inst.Deleting {
		return fmt.Errorf("%w: blocked or deleted fallback instance", errDefinitive)
	}
	slug, err := pointerApp(inst, b.Mime)
	if err != nil {
		return err
	}
	mu := config.Lock().LongOperation(inst, "pointers")
	if err := mu.Lock(); err != nil {
		return err
	}
	defer mu.Unlock()
	resolver, err := NewScopeResolver(inst)
	if err != nil {
		return err
	}
	return createPersonalFromDrive(inst, resolver, b, it, slug, nil)
}

// createPersonalFromDrive creates the personal pointer of a creation in the
// folder, or in the folder of the app without one, unless the instance holds
// it already.
func createPersonalFromDrive(inst *instance.Instance, resolver *ScopeResolver, b *Batch, it *BatchItem, slug string, dir *vfs.DirDoc) error {
	if removed, err := removedAfter(inst, b.Mime, it.DocExternalID, it.AsOf); err != nil || removed {
		return err
	}
	if exists, err := resolver.HasPersonalPointer(b.Mime, it.DocExternalID); err != nil || exists {
		return err
	}
	if held, err := resolver.HoldsInADrive(b.Mime, it.DocExternalID); err != nil || held {
		return err
	}
	if err := checkPointerApp(inst, slug, b.Mime); err != nil {
		return err
	}
	if dir == nil {
		var err error
		dir, err = EnsureFolder(inst, slug)
		if errors.Is(err, errUnsafeFolder) || errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w: no folder for the pointers of %s: %w", errDefinitive, slug, err)
		}
		if err != nil {
			return err
		}
	}
	mime, _ := vfs.ExtractMimeAndClass(b.Mime)
	id, err := resolver.personalPointerID(mime, it.DocExternalID)
	if err != nil || id == "" {
		return err
	}
	doc, err := writePointer(inst, b, it, dir, id, func() (bool, error) {
		held, err := resolver.heldBy(id, mime, it.DocExternalID)
		return held == heldByThePointer, err
	})
	if err != nil || doc == nil {
		return err
	}
	return pushCreatedEvent(inst, doc, b.App, it.Proof, nil)
}

// creationFolder is the folder of the creation and its shared drive, or nil
// when the folder is gone, in the trash, in no known place, or in a drive the
// member may not write to. Without a member, the folder is the person's own:
// in her personal space or in a drive she owns.
func creationFolder(inst *instance.Instance, r *ScopeResolver, it *BatchItem) (*vfs.DirDoc, *sharing.Sharing, error) {
	dir, err := inst.VFS().DirByID(it.DirID)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if dir.RestorePath != "" || vfs.IsInTrash(dir.Fullpath) {
		return nil, nil, nil
	}
	drives, err := r.roots.DriveIDsContaining(dir.ID())
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, vfs.ErrParentDoesNotExist) || errors.Is(err, vfs.ErrIllegalPath) ||
		errors.Is(err, sharing.ErrTrashedFile) || errors.Is(err, sharing.ErrReservedSharingFolder) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if len(drives) == 0 {
		if it.MemberHost != "" {
			return nil, nil, nil
		}
		return dir, nil, nil
	}
	for _, id := range drives {
		s, err := sharing.FindSharing(inst, id)
		if err != nil {
			return nil, nil, err
		}
		// The roots are read once per batch: the drive may be revoked since.
		if s.Active && (it.MemberHost == "" || writes(s, it.MemberHost)) {
			return dir, s, nil
		}
	}
	return nil, nil, nil
}

// writes tells if the member, by the host of her instance, may write to the
// drive.
func writes(s *sharing.Sharing, host string) bool {
	host = strings.ToLower(host)
	return slices.ContainsFunc(s.Members, func(m sharing.Member) bool {
		u, err := url.Parse(m.Instance)
		return err == nil && strings.ToLower(u.Host) == host &&
			m.Status == sharing.MemberStatusReady && !m.ReadOnly
	})
}

// pushCreatedEvent pushes the job that publishes the creation, with the
// proof of the command: the side service gives it back to Docs.
func pushCreatedEvent(inst *instance.Instance, doc *vfs.FileDoc, app, proof string, drive *sharing.Sharing) error {
	id, err := uuid.NewV7()
	if err != nil {
		return err
	}
	data := fileData{
		ID:            doc.ID(),
		DirID:         doc.DirID,
		Name:          doc.DocName,
		Mime:          doc.Mime,
		Metadata:      map[string]string{"externalId": doc.Pointer.ExternalID},
		WrittenBy:     app,
		CreationProof: proof,
		UpdatedAt:     doc.UpdatedAt.UTC(),
	}
	if doc.Pointer.Role != "" {
		data.Metadata["externalRole"] = doc.Pointer.Role
	}
	if data.UpdatedAt.IsZero() {
		data.UpdatedAt = time.Now().UTC()
	}
	if drive != nil {
		data.DriveID, data.DriveName = drive.SID, drive.Description
	}
	raw, err := job.NewMessage(&eventMessage{ID: id.String(), Type: rabbitmq.RoutingKeyDriveFileCreated, Data: data})
	if err != nil {
		return err
	}
	_, err = job.System().PushJob(inst, &job.JobRequest{WorkerType: WorkerEvents, Message: raw})
	return err
}
