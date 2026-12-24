package pointer

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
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
// of the app when no member is named; otherwise the item is refused, as for a
// member the drive refuses. A pointer already
// written by this command, in any of its destinations, is not written again:
// its event is published again while it is pending.
func (r *batchRun) applyCreationFromDrive(inst *instance.Instance, b *Batch, it *BatchItem) error {
	if done, err := createdBefore(inst, b, it); err != nil || done {
		return err
	}
	refused, err := r.createInFolder(inst, b, it)
	if err != nil || !refused {
		return err
	}
	if it.FallbackDestination == nil {
		return fmt.Errorf("%w: no folder the member may write to (gone, or in a drive that refuses her)", errDefinitive)
	}
	return r.createInFallback(inst, b, it)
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
		if err := writePending(inst, inst, mime, it.DocExternalID, id, b.App, it.Proof, drive.SID); err != nil {
			return false, err
		}
		if _, err := writePointer(inst, b, it, dir, id, func() (bool, error) { return true, nil }); err != nil {
			return false, err
		}
		_, err := publishPending(inst, id)
		return false, err
	}
	return false, createPersonalFromDrive(inst, inst, resolver, b, it, slug, dir)
}

// createdBefore tells if a delivery before wrote the pointer of the
// creation, in the drive of its folder, in the personal space of the
// instance, or on the fallback instance, whatever the rights are now. Its
// event is published again if it is still pending.
func createdBefore(inst *instance.Instance, b *Batch, it *BatchItem) (bool, error) {
	mime, _ := vfs.ExtractMimeAndClass(b.Mime)
	// Where a delivery before wrote it, as it recorded it.
	if domain, fileID, err := createdWhere(inst, mime, it.DocExternalID); err != nil {
		return false, err
	} else if domain != "" {
		dest, err := lifecycle.GetInstance(domain)
		if err == nil {
			var file vfs.FileDoc
			err = couchdb.GetDoc(dest, consts.Files, fileID, &file)
			if err == nil && matchesTrustedDocument(&file, mime, it.DocExternalID) {
				_, err = publishPending(dest, fileID)
				return true, err
			}
		}
		if err != nil && !couchdb.IsNotFoundError(err) && !errors.Is(err, instance.ErrNotFound) {
			return false, err
		}
	}
	type candidate struct {
		inst *instance.Instance
		id   string
	}
	// A transient error is returned, not taken as a miss: the creation would
	// run again in another destination. Only a gone folder, a folder of no
	// drive, or an unknown fallback instance is a miss.
	var candidates []candidate
	dir, err := inst.VFS().DirByID(it.DirID)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if err == nil {
		roots, err := sharing.LoadOwnedDriveRoots(inst)
		if err != nil && !couchdb.IsNoDatabaseError(err) {
			return false, err
		}
		if err == nil {
			drives, err := roots.DriveIDsContaining(dir.ID())
			if err != nil && !inNoKnownPlace(err) {
				return false, err
			}
			for _, d := range drives {
				candidates = append(candidates, candidate{inst, uuid.NewV5(pointerNamespace, mime+"\x00"+it.DocExternalID+"\x00"+d).String()})
			}
		}
	}
	personalID := uuid.NewV5(pointerNamespace, mime+"\x00"+it.DocExternalID).String()
	if it.MemberHost == "" {
		candidates = append(candidates, candidate{inst, personalID})
	}
	if it.FallbackDestination != nil {
		fallback, err := lifecycle.GetInstance(it.FallbackDestination.Instance)
		if err != nil && !errors.Is(err, instance.ErrNotFound) && !errors.Is(err, instance.ErrIllegalDomain) {
			return false, err
		}
		if err == nil {
			candidates = append(candidates, candidate{fallback, personalID})
		}
	}
	for _, c := range candidates {
		var file vfs.FileDoc
		err := couchdb.GetDoc(c.inst, consts.Files, c.id, &file)
		if couchdb.IsNotFoundError(err) {
			continue
		}
		if err != nil {
			return false, err
		}
		if !matchesTrustedDocument(&file, mime, it.DocExternalID) {
			continue
		}
		_, err = publishPending(c.inst, c.id)
		return true, err
	}
	return false, nil
}

// createInFallback creates the pointer on the fallback instance, the one of
// the person, in the folder of the app.
func (r *batchRun) createInFallback(cmd *instance.Instance, b *Batch, it *BatchItem) error {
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
	return createPersonalFromDrive(cmd, inst, resolver, b, it, slug, nil)
}

// createPersonalFromDrive creates the personal pointer of a creation in the
// folder, or in the folder of the app without one, unless the instance holds
// it already.
func createPersonalFromDrive(cmd, inst *instance.Instance, resolver *ScopeResolver, b *Batch, it *BatchItem, slug string, dir *vfs.DirDoc) error {
	// A newer sync of this instance, which may have dropped the tombstone of
	// the document, wins over a creation read before it.
	if mark, err := readSyncMark(inst, b.Mime); err != nil || it.AsOf.Before(mark) {
		return err
	}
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
	if err := writePending(cmd, inst, mime, it.DocExternalID, id, b.App, it.Proof, ""); err != nil {
		return err
	}
	if _, err := writePointer(inst, b, it, dir, id, func() (bool, error) {
		held, err := resolver.heldBy(id, mime, it.DocExternalID)
		return held == heldByThePointer, err
	}); err != nil {
		return err
	}
	_, err = publishPending(inst, id)
	return err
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
	if inNoKnownPlace(err) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if len(drives) == 0 {
		if it.MemberHost != "" {
			return nil, nil, nil
		}
		// As for any personal pointer: a folder shared by a sharing or a
		// link is not used, the pointer goes to the folder of the app.
		private, err := privateFolder(inst, dir.ID())
		if err != nil || private == nil {
			return nil, nil, err
		}
		return private, nil, nil
	}
	// Nested drives: the one whose root is the closest to the folder first.
	byRoot := map[string]*sharing.Sharing{}
	for _, id := range drives {
		s, err := sharing.FindSharing(inst, id)
		if err != nil {
			return nil, nil, err
		}
		if root, err := s.DriveRootID(); err == nil {
			byRoot[root] = s
		}
	}
	for current, depth := dir, 0; current != nil && depth < 256; depth++ {
		if s := byRoot[current.ID()]; s != nil && s.Active && (it.MemberHost == "" || memberMayWrite(s, it.MemberHost)) {
			return dir, s, nil
		}
		if current.DirID == "" || current.ID() == consts.RootDirID {
			break
		}
		if current, err = inst.VFS().DirByID(current.DirID); err != nil {
			return nil, nil, err
		}
	}
	return nil, nil, nil
}

// inNoKnownPlace tells the errors of the drive of a folder that mean it is
// in no place a creation may go: gone, in the trash, or reserved.
func inNoKnownPlace(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, vfs.ErrParentDoesNotExist) || errors.Is(err, vfs.ErrIllegalPath) ||
		errors.Is(err, sharing.ErrTrashedFile) || errors.Is(err, sharing.ErrReservedSharingFolder)
}

// memberMayWrite tells if the member, by the host of her instance, may write
// to the drive.
func memberMayWrite(s *sharing.Sharing, host string) bool {
	return slices.ContainsFunc(s.Members, func(m sharing.Member) bool {
		return m.InstanceHost() != "" && strings.EqualFold(m.InstanceHost(), host) &&
			m.Status == sharing.MemberStatusReady && !m.ReadOnly
	})
}
