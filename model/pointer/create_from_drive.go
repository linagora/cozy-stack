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
// its event is published again while it is pending. A personal pointer an
// ensure or a sync wrote before, that nobody touched since, is the one of
// the creation: see adoptPointer and dropUntouched.
func (r *batchRun) applyCreationFromDrive(inst *instance.Instance, b *Batch, it *BatchItem) error {
	done, untouched, err := createdBefore(inst, b, it)
	if err == nil && !done {
		err = r.create(inst, b, it, untouched)
	}
	if err != nil {
		return err
	}
	return finishDrop(inst, b, it)
}

func (r *batchRun) create(inst *instance.Instance, b *Batch, it *BatchItem, untouched *candidate) error {
	refused, err := r.createInFolder(inst, b, it, untouched)
	if err != nil || !refused {
		return err
	}
	if it.FallbackDestination == nil {
		return fmt.Errorf("%w: no folder the member may write to (gone, or in a drive that refuses her)", errDefinitive)
	}
	return r.createInFallback(inst, b, it, untouched)
}

// createInFolder creates the pointer in the folder of the creation, or in the
// folder of the app when it is gone. It tells when the folder refuses the
// member, or is gone and a fallback is given.
func (r *batchRun) createInFolder(inst *instance.Instance, b *Batch, it *BatchItem, untouched *candidate) (bool, error) {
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
		// Recorded before the pointer of the drive, dropped after it. Only on
		// the instance of the person: the fallback is not proof of it.
		if untouched != nil && (untouched.inst.Domain == inst.Domain || strings.EqualFold(untouched.inst.Domain, it.MemberHost)) {
			if err := updateRecord(inst, mime, it.DocExternalID, map[string]interface{}{"drop": untouched.inst.Domain}); err != nil {
				return false, err
			}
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
	return false, createPersonalFromDrive(inst, inst, resolver, b, it, slug, dir, untouched)
}

type candidate struct {
	inst *instance.Instance
	id   string
}

func personalID(mime, docExternalID string) string {
	return uuid.NewV5(pointerNamespace, mime+"\x00"+docExternalID).String()
}

// createdBefore tells if a delivery before wrote the pointer of the
// creation, in the drive of its folder, in the personal space of the
// instance, or on the fallback instance, whatever the rights are now. Its
// event is published again if it is still pending. A personal pointer no
// creation recorded, that nobody touched, is not done: it is returned.
func createdBefore(inst *instance.Instance, b *Batch, it *BatchItem) (bool, *candidate, error) {
	mime, _ := vfs.ExtractMimeAndClass(b.Mime)
	// Where a delivery before wrote it, as it recorded it.
	if domain, fileID, err := createdWhere(inst, mime, it.DocExternalID); err != nil {
		return false, nil, err
	} else if domain != "" {
		dest, err := lifecycle.GetInstance(domain)
		if err == nil {
			var file vfs.FileDoc
			err = couchdb.GetDoc(dest, consts.Files, fileID, &file)
			if err == nil && matchesTrustedDocument(&file, mime, it.DocExternalID) {
				_, err = publishPending(dest, fileID)
				return true, nil, err
			}
		}
		if err != nil && !couchdb.IsNotFoundError(err) && !errors.Is(err, instance.ErrNotFound) {
			return false, nil, err
		}
	}
	// A transient error is returned, not taken as a miss: the creation would
	// run again in another destination. Only a gone folder, a folder of no
	// drive, or an unknown fallback instance is a miss.
	var candidates []candidate
	dir, err := inst.VFS().DirByID(it.DirID)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, nil, err
	}
	if err == nil {
		roots, err := sharing.LoadOwnedDriveRoots(inst)
		if err != nil && !couchdb.IsNoDatabaseError(err) {
			return false, nil, err
		}
		if err == nil {
			drives, err := roots.DriveIDsContaining(dir.ID())
			if err != nil && !inNoKnownPlace(err) {
				return false, nil, err
			}
			for _, d := range drives {
				candidates = append(candidates, candidate{inst, uuid.NewV5(pointerNamespace, mime+"\x00"+it.DocExternalID+"\x00"+d).String()})
			}
		}
	}
	personal := personalID(mime, it.DocExternalID)
	if it.MemberHost == "" {
		candidates = append(candidates, candidate{inst, personal})
	}
	if it.FallbackDestination != nil {
		fallback, err := lifecycle.GetInstance(it.FallbackDestination.Instance)
		if err != nil && !errors.Is(err, instance.ErrNotFound) && !errors.Is(err, instance.ErrIllegalDomain) {
			return false, nil, err
		}
		if err == nil {
			candidates = append(candidates, candidate{fallback, personal})
		}
	}
	for _, c := range candidates {
		var file vfs.FileDoc
		err := couchdb.GetDoc(c.inst, consts.Files, c.id, &file)
		if couchdb.IsNotFoundError(err) {
			continue
		}
		if err != nil {
			return false, nil, err
		}
		if !matchesTrustedDocument(&file, mime, it.DocExternalID) {
			continue
		}
		// A blocked or deleted instance is not written: its pointer is not
		// this creation, which goes on elsewhere.
		if c.id == personal && (c.inst.Blocked || c.inst.Deleting) {
			continue
		}
		if c.id == personal {
			ok, err := takeable(c.inst, &file)
			if err != nil {
				return false, nil, err
			}
			if ok {
				return false, &c, nil
			}
		}
		_, err = publishPending(c.inst, c.id)
		return true, nil, err
	}
	return false, nil, nil
}

// takeable tells if a creation may take the personal pointer over: untouched,
// still in the personal space (not in a drive its folder entered, nor the
// root of a drive of one file), on an instance neither blocked nor deleted.
func takeable(inst *instance.Instance, file *vfs.FileDoc) (bool, error) {
	if inst.Blocked || inst.Deleting {
		return false, nil
	}
	if untouched, err := untouchedPointer(inst, file); err != nil || !untouched {
		return false, err
	}
	r, err := NewScopeResolver(inst)
	if err != nil {
		return false, err
	}
	place, err := r.placementOf(file)
	return place == placePersonal, err
}

// createInFallback creates the pointer on the fallback instance, the one of
// the person, in the folder of the app.
func (r *batchRun) createInFallback(cmd *instance.Instance, b *Batch, it *BatchItem, untouched *candidate) error {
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
	return createPersonalFromDrive(cmd, inst, resolver, b, it, slug, nil, untouched)
}

// createPersonalFromDrive creates the personal pointer of a creation in the
// folder, or in the folder of the app without one, unless the instance holds
// it already.
func createPersonalFromDrive(cmd, inst *instance.Instance, resolver *ScopeResolver, b *Batch, it *BatchItem, slug string, dir *vfs.DirDoc, untouched *candidate) error {
	if untouched != nil && untouched.inst.Domain == inst.Domain {
		return adoptPointer(cmd, inst, b, it, dir, untouched.id)
	}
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

// adoptPointer makes the personal pointer an ensure or a sync wrote, that
// nobody touched since, the one of the creation, even after a newer sync: it
// goes to the folder, or stays without one, and is told with the proof. The
// move comes before the record, for the event to name the folder: after a
// stop between the two, the next delivery finds it untouched in the folder.
func adoptPointer(cmd, inst *instance.Instance, b *Batch, it *BatchItem, dir *vfs.DirDoc, id string) error {
	fs := inst.VFS()
	file, err := fs.FileByID(id)
	if err != nil {
		return err
	}
	mime, _ := vfs.ExtractMimeAndClass(b.Mime)
	if !matchesTrustedDocument(file, mime, it.DocExternalID) {
		return nil
	}
	if ok, err := takeable(inst, file); err != nil || !ok {
		return err
	}
	if dir != nil && file.DirID != dir.ID() {
		dirID, name := dir.ID(), file.DocName
		if taken, err := fs.GetIndexer().DirChildExists(dirID, name); err != nil {
			return err
		} else if taken {
			name = vfs.ConflictName(fs, dirID, name, true)
		}
		markWrite(inst, b, file, *file.Pointer)
		if _, err := vfs.ModifyFileMetadata(fs, file, &vfs.DocPatch{DirID: &dirID, Name: &name}); err != nil {
			return err
		}
	}
	if err := writePending(cmd, inst, mime, it.DocExternalID, id, b.App, it.Proof, ""); err != nil {
		return err
	}
	_, err = publishPending(inst, id)
	return err
}

// finishDrop removes the personal pointer an ensure or a sync wrote, that
// nobody touched, once the creation is in a drive: recorded before the
// pointer of the drive, dropped after it, a stop between the two leaves both
// and the next delivery ends it.
func finishDrop(cmd *instance.Instance, b *Batch, it *BatchItem) error {
	mime, _ := vfs.ExtractMimeAndClass(b.Mime)
	var marker couchdb.JSONDoc
	err := couchdb.GetDoc(cmd, consts.PointerSyncs, creationID(mime, it.DocExternalID), &marker)
	if couchdb.IsNotFoundError(err) {
		return nil
	}
	if err != nil {
		return err
	}
	domain, _ := marker.M["drop"].(string)
	if domain == "" {
		return nil
	}
	// A drop left by a delivery that stopped before the pointer of the drive:
	// a next one that took the pointer over kept it as the creation's.
	if marker.M["instance"] == domain && marker.M["file_id"] == personalID(mime, it.DocExternalID) {
		return updateRecord(cmd, mime, it.DocExternalID, map[string]interface{}{"drop": nil})
	}
	inst, err := lifecycle.GetInstance(domain)
	if err == nil {
		err = dropUntouched(inst, mime, it.DocExternalID)
	}
	if err != nil && !errors.Is(err, instance.ErrNotFound) {
		return err
	}
	return updateRecord(cmd, mime, it.DocExternalID, map[string]interface{}{"drop": nil})
}

// dropUntouched removes the personal pointer of the document if nobody
// touched it.
func dropUntouched(inst *instance.Instance, mime, docExternalID string) error {
	mu := config.Lock().LongOperation(inst, "pointers")
	if err := mu.Lock(); err != nil {
		return err
	}
	defer mu.Unlock()
	file, err := inst.VFS().FileByID(personalID(mime, docExternalID))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !matchesTrustedDocument(file, mime, docExternalID) {
		return nil
	}
	if ok, err := takeable(inst, file); err != nil || !ok {
		return err
	}
	return removePointer(inst, file)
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
		// A folder shared by a sharing is not used, the pointer goes to the
		// folder of the app. A public link shows the pointer without its
		// identity, so a folder with a link is used.
		private, err := linkedFolder(inst, dir.ID())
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
