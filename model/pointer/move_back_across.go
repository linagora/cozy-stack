package pointer

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/gofrs/uuid/v5"
)

// movedOutFor is how long the folder a pointer left for another instance
// lets the app put it back there.
const movedOutFor = 24 * time.Hour

// moveBackSkew is how far behind the clock of the stack the clock of the
// service may be, for a move back read after the move.
const moveBackSkew = 10 * time.Second

// RecordMovedOut keeps on the instance the folder a pointer left for another
// instance of the stack: when the app refuses the move, its side service may
// put the pointer back in that folder, and in no other.
// The move route writes it before it destroys the file, and fails without
// it. The folders kept more than a day ago go at the same time. Without
// pointers.commands, the app is not told and nothing is kept.
func RecordMovedOut(inst *instance.Instance, file *vfs.FileDoc) error {
	if !config.GetConfig().PointerCommands || !isRenamePointer(file.Pointer) {
		return nil
	}
	if err := purgeMovedOut(inst); err != nil {
		return err
	}
	// A drive kept by a folder move that failed goes: this folder stays.
	return writeMovedOut(inst, movedOutID(file.Mime, file.DirID, file.Pointer.ExternalID), "", false)
}

// RecordMovedOutWithFolder keeps, for a pointer moved with its folder to
// another instance, the drive it left (the closest one): the move destroys
// its folders, so the side service puts it back at the root of that drive.
// moved holds the IDs of the folders the move takes: a drive whose root is
// one of them goes with the move, and nothing is kept. The move route writes
// it before it destroys the file, and fails without it.
func RecordMovedOutWithFolder(inst *instance.Instance, file *vfs.FileDoc, drive string, moved map[string]string) error {
	if !config.GetConfig().PointerCommands || !isRenamePointer(file.Pointer) {
		return nil
	}
	id := movedOutID(file.Mime, file.DirID, file.Pointer.ExternalID)
	if drive == "" {
		// An older record would let a refusal write into the folder the move
		// destroys.
		return forgetMovedOut(inst, id)
	}
	s, err := sharing.FindSharing(inst, drive)
	if err != nil {
		return err
	}
	root, err := s.DriveRootID()
	if err != nil {
		return err
	}
	if _, gone := moved[root]; gone {
		return forgetMovedOut(inst, id)
	}
	return writeMovedOut(inst, id, drive, false)
}

// RecordMovedOutOfPersonalFolder keeps, for a pointer moved with its folder
// from the personal space to another instance, that it left the personal
// space: the move destroys its folders, so the side service puts it back in
// the folder of its app. moved holds the IDs of the folders the move takes:
// when the folder of the app is one of them, it is no longer the folder of
// the app, and the pointer comes back to a new one. The move route writes it
// before it destroys the file, and fails without it.
func RecordMovedOutOfPersonalFolder(inst *instance.Instance, file *vfs.FileDoc, moved map[string]string) error {
	if !config.GetConfig().PointerCommands || !isRenamePointer(file.Pointer) {
		return nil
	}
	if err := detachMovedAppFolder(inst, file.Mime, moved); err != nil {
		return err
	}
	return writeMovedOut(inst, movedOutID(file.Mime, file.DirID, file.Pointer.ExternalID), "", true)
}

// detachMovedAppFolder unbinds the folder of the app of the pointers when
// the move takes it, so that a refusal read before the move ends does not
// write into the folder the move destroys. Without a single app for the mime
// type, the move back is refused anyway.
func detachMovedAppFolder(inst *instance.Instance, mime string, moved map[string]string) error {
	slug, err := pointerApp(inst, mime)
	if errors.Is(err, errDefinitive) {
		return nil
	}
	if err != nil {
		return err
	}
	mu := config.Lock().LongOperation(inst, "pointer-folder-"+slug)
	if err := mu.Lock(); err != nil {
		return err
	}
	defer mu.Unlock()
	var binding couchdb.JSONDoc
	err = couchdb.GetDoc(inst, consts.PointerFolders, slug, &binding)
	if couchdb.IsNotFoundError(err) {
		return nil
	}
	if err != nil {
		return err
	}
	dirID, _ := binding.M["directory_id"].(string)
	if _, gone := moved[dirID]; !gone {
		return nil
	}
	binding.Type = consts.PointerFolders
	binding.M["directory_id"] = ""
	return couchdb.UpdateDoc(inst, &binding)
}

// writeMovedOut keeps the folder left now, with the drive left with its
// folder, if any, or whether it left the personal space with its folder.
func writeMovedOut(inst *instance.Instance, id, drive string, personal bool) error {
	doc, err := readSyncDoc(inst, id)
	if err != nil {
		return err
	}
	if doc == nil {
		doc = &couchdb.JSONDoc{M: map[string]interface{}{"_id": id}}
	}
	doc.Type = consts.PointerSyncs
	doc.M["asOf"] = time.Now().UTC().Format(time.RFC3339Nano)
	delete(doc.M, "drive")
	delete(doc.M, "personal")
	delete(doc.M, "taken")
	if drive != "" {
		doc.M["drive"] = drive
	}
	if personal {
		doc.M["personal"] = true
	}
	if doc.Rev() != "" {
		return couchdb.UpdateDoc(inst, doc)
	}
	return couchdb.CreateNamedDocWithDB(inst, doc)
}

// PurgeMovedOut drops the folders kept for more than a day: the move of a
// folder calls it once, before RecordMovedOutWithFolder for each pointer.
func PurgeMovedOut(inst *instance.Instance) error {
	if !config.GetConfig().PointerCommands {
		return nil
	}
	return purgeMovedOut(inst)
}

// movedOut is what the move kept for the document: when it left, the drive
// it left with its folder, or whether it left the personal space with its
// folder, and the asOf of the move back that used it.
type movedOut struct {
	left     time.Time
	drive    string
	personal bool
	taken    string
}

// readMovedOut reads what the move kept for the document. An unreadable date
// counts as no record.
func readMovedOut(inst *instance.Instance, id string) (movedOut, error) {
	doc, err := readSyncDoc(inst, id)
	if err != nil || doc == nil {
		return movedOut{}, err
	}
	left := asOfOf(doc)
	if left.IsZero() {
		return movedOut{}, nil
	}
	drive, _ := doc.M["drive"].(string)
	personal, _ := doc.M["personal"].(bool)
	taken, _ := doc.M["taken"].(string)
	return movedOut{left: left, drive: drive, personal: personal, taken: taken}, nil
}

// ownedDriveRoot is the root folder of an active drive the instance owns.
func ownedDriveRoot(inst *instance.Instance, sid string) (string, error) {
	s, err := sharing.FindSharing(inst, sid)
	if couchdb.IsNotFoundError(err) {
		return "", fmt.Errorf("%w: the drive is gone", errDefinitive)
	}
	if err != nil {
		return "", err
	}
	if !s.Owner || !s.Drive || !s.Active || !s.HasDirectoryDriveRoot() {
		return "", fmt.Errorf("%w: the drive is gone", errDefinitive)
	}
	return s.DriveRootID()
}

const movedOutPrefix = "moved-out:"

// movedOutID keeps the mime type, the folder and the document apart: neither
// a mime type nor a folder ID has a colon.
func movedOutID(mime, dirID, docExternalID string) string {
	return movedOutPrefix + mime + ":" + dirID + ":" + docExternalID
}

// purgeMovedOut drops the folders kept for more than a day, page after page.
func purgeMovedOut(inst *instance.Instance) error {
	for start := movedOutPrefix; ; {
		var docs []couchdb.JSONDoc
		req := &couchdb.AllDocsRequest{StartKey: start, EndKey: movedOutPrefix + "\uffff", Limit: tombstonePage}
		err := couchdb.GetAllDocs(inst, consts.PointerSyncs, req, &docs)
		if couchdb.IsNoDatabaseError(err) {
			return nil
		}
		if err != nil {
			return err
		}
		for i := range docs {
			doc := &docs[i]
			left := asOfOf(doc)
			if strings.HasPrefix(doc.ID(), movedOutPrefix) && (left.IsZero() || time.Since(left) > movedOutFor) {
				if err := dropMovedOut(inst, doc); err != nil {
					return err
				}
			}
		}
		if len(docs) < tombstonePage {
			return nil
		}
		start = docs[len(docs)-1].ID() + "\x00"
	}
}

func dropMovedOut(inst *instance.Instance, doc *couchdb.JSONDoc) error {
	doc.Type = consts.PointerSyncs
	if err := couchdb.DeleteDoc(inst, doc); err != nil && !couchdb.IsNotFoundError(err) {
		return err
	}
	return nil
}

// forgetMovedOut drops the folder kept for the document.
func forgetMovedOut(inst *instance.Instance, id string) error {
	doc, err := readSyncDoc(inst, id)
	if err != nil || doc == nil {
		return err
	}
	return dropMovedOut(inst, doc)
}

// takeMovedOut marks the folder kept as used by the move back of that asOf:
// a move back is done once, and the same command again finds it done. The
// purge drops it with the others.
func takeMovedOut(inst *instance.Instance, id, asOf string) error {
	doc, err := readSyncDoc(inst, id)
	if err != nil || doc == nil {
		return err
	}
	doc.Type = consts.PointerSyncs
	doc.M["taken"] = asOf
	return couchdb.UpdateDoc(inst, doc)
}

// isMoveBackAcross matches the ensure a side service sends to the instance
// a pointer left for another one, when the app refused the move: the folder
// it left, without a fileId (the file went with the move) or a proof.
func isMoveBackAcross(it *BatchItem) bool {
	return it.Op == OpEnsure && it.DirID != "" && it.FileID == "" && it.Proof == "" && it.Scope == "" &&
		it.MemberHost == "" && it.FallbackDestination == nil && !it.OnlyIfExists &&
		(it.Trashed == nil || !*it.Trashed) && len(it.Wanted) == 0 && validRole(it.Role) &&
		len(it.DocExternalID) <= maxExternalID
}

// applyMoveBackAcross writes the pointer back in the folder it left for
// another instance, when the stack kept that folder for the document less
// than a day ago and before the command was read, and drops the folder kept.
// A pointer moved with its folder goes to the root of the drive it left, or,
// from the personal space, to the folder of its app.
// A live pointer of the document already there (anywhere in the drive of the
// folder, or in the personal space) is kept alone.
// Another folder, or one gone, in the trash or in no known place, refuses the
// command: handleBatch then keeps the pointer on the other instance.
func (r *batchRun) applyMoveBackAcross(inst *instance.Instance, b *Batch, it *BatchItem) error {
	slug, err := r.pointerApp(inst, b.Mime)
	if err != nil {
		return err
	}
	mu := config.Lock().LongOperation(inst, "pointers")
	if err := mu.Lock(); err != nil {
		return err
	}
	defer mu.Unlock()

	mime, _ := vfs.ExtractMimeAndClass(b.Mime)
	kept := movedOutID(mime, it.DirID, it.DocExternalID)
	resolver, err := r.resolver(inst)
	if err != nil {
		return err
	}
	rec, err := readMovedOut(inst, kept)
	if err != nil {
		return err
	}
	asOf := it.AsOf.UTC().Format(time.RFC3339Nano)
	if rec.taken == asOf {
		// The batch came again: this command is done.
		return nil
	}
	left := rec.left
	dirID := it.DirID
	var dir *vfs.DirDoc
	place := placePersonal
	if !rec.personal {
		if rec.drive != "" {
			// Moved with its folder, which the move destroys: it comes back at
			// the root of the drive it left.
			if dirID, err = ownedDriveRoot(inst, rec.drive); err != nil {
				return err
			}
		}
		dir, err = inst.VFS().DirByID(dirID)
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%w: the folder is gone", errDefinitive)
		}
		if err != nil {
			return err
		}
		place, err = resolver.dirPlacement(dirID)
		if err != nil {
			return err
		} else if place == placeUnknown {
			return fmt.Errorf("%w: the folder is in no known place", errDefinitive)
		}
	}
	if there, err := livePointerFor(inst, resolver, place, mime, it.DocExternalID, dirID); err != nil {
		return err
	} else if there {
		if rec.taken != "" {
			// Another answer to the same move: the pointer is back, and the
			// first answer keeps its mark for its replay.
			return nil
		}
		return takeMovedOut(inst, kept, asOf)
	}
	if rec.taken != "" {
		return fmt.Errorf("%w: the folder kept was used by another move back", errDefinitive)
	}
	if left.IsZero() || time.Since(left) > movedOutFor {
		return fmt.Errorf("%w: no pointer of the document left this folder", errDefinitive)
	}
	if it.AsOf.Before(left.Add(-moveBackSkew)) {
		return fmt.Errorf("%w: the command was read before the move", errDefinitive)
	}
	if place != placeDrive {
		// The person lost the document after the command was read: the move
		// back is done without a pointer.
		if lost, err := lostSince(inst, mime, it.DocExternalID, it.AsOf); err != nil {
			return err
		} else if lost {
			return takeMovedOut(inst, kept, asOf)
		}
	}
	if rec.personal {
		// Moved with a personal folder, which the move destroys: it comes
		// back in the folder of its app, checked again right before the write.
		if dir, err = appFolderForMoveBack(inst, slug, b.Mime); err != nil {
			return err
		}
	}
	// One pointer for one move out, if the folder kept outlives the write.
	id := uuid.NewV5(pointerNamespace, "back\x00"+mime+"\x00"+it.DocExternalID+"\x00"+it.DirID+"\x00"+
		left.UTC().Format(time.RFC3339Nano)).String()
	var file vfs.FileDoc
	if err := couchdb.GetDoc(inst, consts.Files, id, &file); couchdb.IsNotFoundError(err) {
		if _, err := writePointer(inst, b, it, dir, id, func() (bool, error) { return true, nil }); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	return takeMovedOut(inst, kept, asOf)
}

// lostSince tells if a personal sync or a removal of the document came after
// the time, as for a new personal pointer.
func lostSince(inst *instance.Instance, mime, docExternalID string, at time.Time) (bool, error) {
	mark, err := readSyncMark(inst, mime)
	if err != nil || at.Before(mark) {
		return err == nil, err
	}
	return removedAfter(inst, mime, docExternalID, at)
}

// appFolderForMoveBack is the private folder of the app of the pointers, as
// for a new personal pointer.
func appFolderForMoveBack(inst *instance.Instance, slug, mime string) (*vfs.DirDoc, error) {
	if err := checkPointerApp(inst, slug, mime); err != nil {
		return nil, err
	}
	dir, err := EnsureFolder(inst, slug)
	if errors.Is(err, errUnsafeFolder) || errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("%w: no folder for the pointers of %s: %w", errDefinitive, slug, err)
	}
	if err != nil {
		return nil, err
	}
	if current, err := privateFolder(inst, dir.ID()); err != nil {
		return nil, err
	} else if current == nil {
		return nil, fmt.Errorf("%w: no folder for the pointers of %s: %w", errDefinitive, slug, errUnsafeFolder)
	}
	return dir, nil
}

// livePointerFor tells if the person already has a pointer of the document
// out of the trash where the move back would write one: anywhere in the
// personal space, or in the drive of the folder.
func livePointerFor(inst *instance.Instance, r *ScopeResolver, place placement, mime, docExternalID, dirID string) (bool, error) {
	if place != placeDrive {
		files, err := r.FindTrustedByExternalID(mime, docExternalID, ScopePersonal)
		if err != nil {
			return false, err
		}
		return slices.ContainsFunc(files, func(f *vfs.FileDoc) bool { return !f.Trashed }), nil
	}
	files, err := r.FindTrustedByExternalID(mime, docExternalID, ScopeDrive)
	if err != nil || len(files) == 0 {
		return false, err
	}
	roots, err := sharing.LoadOwnedDriveRoots(inst)
	if err != nil {
		return false, err
	}
	drive, err := roots.ClosestDriveIDContaining(dirID)
	if err != nil {
		return false, err
	}
	for _, f := range files {
		if f.Trashed {
			continue
		}
		if in, err := roots.ClosestDriveIDContaining(f.DirID); err == nil && in == drive {
			return true, nil
		} else if err != nil && !inNoKnownPlace(err) {
			return false, err
		}
	}
	return false, nil
}
