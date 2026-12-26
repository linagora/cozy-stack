package pointer

import (
	"fmt"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

// isFileCommand matches the commands a side service sends to the one file of
// an event when the app refused what was done to it in Drive: an ensure that
// gives it back the title of the document, or its folder with a dirId, and a
// trash, a remove or a restore of that file alone. Never a scope, a creation
// or a sync.
func isFileCommand(it *BatchItem) bool {
	if it.FileID == "" || it.Scope != "" || it.MemberHost != "" || it.FallbackDestination != nil ||
		it.Proof != "" || len(it.Wanted) != 0 || !validRole(it.Role) || len(it.DocExternalID) > maxExternalID {
		return false
	}
	switch it.Op {
	case OpEnsure:
		// Back to its folder, or a title in the one it is in: with a fileId,
		// never a creation, onlyIfExists or not.
		return it.Trashed == nil && (it.DirID == "" || !it.OnlyIfExists) && (it.DirID != "" || it.RefusedDirID == "")
	case OpTrash, OpRemove, OpRestore:
		return it.DirID == "" && it.RefusedDirID == "" && !it.OnlyIfExists && it.Trashed == nil
	}
	return false
}

// applyFile applies a command to the named file, personal or in a drive the
// instance owns, when it holds the identity of the document. A file that is
// gone, in the trash (but for a restore), in no known place, no longer a
// pointer, or changed in Drive since the read changes nothing; a file of another document refuses
// the command. A copy still waiting for its own document, in the trash too,
// takes the ensure of that document, and a trash or a remove under the
// document copied (applyPendingCopy).
func (r *batchRun) applyFile(inst *instance.Instance, b *Batch, it *BatchItem) error {
	// Refused here rather than with the batch: the other items still apply.
	if it.DirID != "" && it.RefusedDirID == "" {
		return fmt.Errorf("%w: a move back names the folder of the move it answers", errDefinitive)
	}
	if _, err := r.pointerApp(inst, b.Mime); err != nil {
		return err
	}
	mu := config.Lock().LongOperation(inst, "pointers")
	if err := mu.Lock(); err != nil {
		return err
	}
	defer mu.Unlock()

	file := &vfs.FileDoc{}
	err := couchdb.GetDoc(inst, consts.Files, it.FileID, file)
	if couchdb.IsNotFoundError(err) && !couchdb.IsNoDatabaseError(err) {
		return nil
	}
	if err != nil {
		return err
	}
	// Gone, or no longer a pointer (a remove took its identity meanwhile): a
	// miss, as for an ordinary ensure.
	if file.Type != consts.FileType || file.Pointer == nil {
		return nil
	}
	if isPendingCopy(file.Pointer) {
		resolver, err := r.resolver(inst)
		if err != nil {
			return err
		}
		place, err := resolver.placementOf(file)
		if err != nil || place == placeUnknown {
			return err
		}
		return applyPendingCopy(inst, resolver, place, b, it, file)
	}
	if it.Op == OpRestore {
		return r.restoreFile(inst, b, it, file)
	}
	// In the trash: a miss too.
	if file.Trashed {
		return nil
	}
	if !matchesTrustedDocument(file, b.Mime, it.DocExternalID) {
		return fmt.Errorf("%w: the file holds no such document", errDefinitive)
	}
	// A rename made in Drive since the service read wins: its own event
	// brings the service in step.
	if changedSince(file, it.AsOf) || file.Pointer.AsOf.After(it.AsOf) {
		return nil
	}
	resolver, err := r.resolver(inst)
	if err != nil {
		return err
	}
	place, err := resolver.placementOf(file)
	if err != nil {
		return err
	}
	if place == placeUnknown {
		return nil
	}
	if place == placePersonal {
		mark, err := readSyncMark(inst, b.Mime)
		if err != nil {
			return err
		}
		if it.AsOf.Before(mark) {
			return nil
		}
	}
	item := *it
	if item.Role == "" {
		item.Role = file.Pointer.Role
	}
	switch {
	case it.Op == OpRemove:
		// That file only: the service brings the people of the document in
		// step right after, so no tombstone keeps their pointers away.
		return removePointer(inst, file)
	case it.Op == OpTrash:
		trashed := true
		item = BatchItem{Op: OpEnsure, DocExternalID: it.DocExternalID, Name: file.DocName,
			Role: file.Pointer.Role, Trashed: &trashed, AsOf: it.AsOf}
	case it.DirID != "" && it.DirID != file.DirID:
		// Moved on since the refused move: its own event brings the answer.
		if file.DirID != it.RefusedDirID {
			return nil
		}
		return moveBack(inst, resolver, b, &item, file)
	}
	return updatePointer(inst, b, &item, file)
}

// restoreFile takes the file of a restore out of the trash, which the side
// service sends when the app refuses its trash: where a restore of the person
// would put it, out of the drives for a personal pointer, in its drive for a
// drive pointer. A restore older than the trash, or than the last command
// applied to the pointer, changes nothing.
func (r *batchRun) restoreFile(inst *instance.Instance, b *Batch, it *BatchItem, file *vfs.FileDoc) error {
	if !file.Trashed || trashedWithItsFolder(file) {
		return nil
	}
	if !matchesTrustedDocument(file, b.Mime, it.DocExternalID) {
		return fmt.Errorf("%w: the file holds no such document", errDefinitive)
	}
	// Changed by the person since, a rename in the trash too: as applyPersonal,
	// a restore refused makes no folder and keeps where it is to go back to.
	if file.Pointer.AsOf.After(it.AsOf) || changedSince(file, it.AsOf) {
		return nil
	}
	resolver, err := r.resolver(inst)
	if err != nil {
		return err
	}
	if at, err := resolver.trashedAt(file); err != nil || at.After(it.AsOf) {
		return err
	}
	place, err := resolver.placementOf(file)
	if err != nil {
		return err
	}
	switch place {
	case placePersonal:
		mark, err := readSyncMark(inst, b.Mime)
		if err != nil || it.AsOf.Before(mark) {
			return err
		}
		slug, err := r.pointerApp(inst, b.Mime)
		if err != nil {
			return err
		}
		if err := restoreOutOfDrives(inst, resolver, slug, file); err != nil {
			return err
		}
	case placeDrive:
		if back, err := restoresIntoItsDrive(inst, resolver, file); err != nil || !back {
			return err
		}
	default:
		return nil
	}
	restored := false
	return updatePointer(inst, b, &BatchItem{Op: OpEnsure, DocExternalID: it.DocExternalID, Name: file.DocName,
		Role: file.Pointer.Role, Trashed: &restored, AsOf: it.AsOf}, file)
}

// moveBack puts a pointer back in the folder it came from, with the title of
// the document. A folder that is gone, in the trash, or in no known place
// (a folder of sharings received) changes nothing: the pointer stays.
func moveBack(inst *instance.Instance, resolver *ScopeResolver, b *Batch, it *BatchItem, file *vfs.FileDoc) error {
	fs := inst.VFS()
	if place, err := resolver.dirPlacement(it.DirID); err != nil || place == placeUnknown {
		return err
	}
	name := file.DocName
	if !sameTitle(name, it.Name) {
		name = it.Name
	}
	if taken, err := fs.GetIndexer().DirChildExists(it.DirID, name); err != nil {
		return err
	} else if taken {
		name = vfs.ConflictName(fs, it.DirID, name, true)
	}
	markWrite(inst, b, file, vfs.Pointer{ExternalID: it.DocExternalID, Role: it.Role, AsOf: it.AsOf.UTC()})
	_, err := vfs.ModifyFileMetadata(fs, file, &vfs.DocPatch{DirID: &it.DirID, Name: &name})
	return err
}
