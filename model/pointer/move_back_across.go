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
	return writeMovedOut(inst, movedOutID(file.Mime, file.DirID, file.Pointer.ExternalID), "")
}

// RecordMovedOutWithFolder keeps, for a pointer moved with its folder to
// another instance, the drive it left (the closest one): the move destroys
// its folders, so the side service puts it back at the root of that drive.
// moved holds the IDs of the folders the move takes: a drive whose root is
// one of them goes with the move, and nothing is kept. The move route writes
// it before it destroys the file, and fails without it.
func RecordMovedOutWithFolder(inst *instance.Instance, file *vfs.FileDoc, drive string, moved map[string]string) error {
	if !config.GetConfig().PointerCommands || !isRenamePointer(file.Pointer) || drive == "" {
		return nil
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
		return nil
	}
	return writeMovedOut(inst, movedOutID(file.Mime, file.DirID, file.Pointer.ExternalID), drive)
}

// writeMovedOut keeps the folder left now, with the drive left with its
// folder, if any.
func writeMovedOut(inst *instance.Instance, id, drive string) error {
	doc := couchdb.JSONDoc{Type: consts.PointerSyncs, M: map[string]interface{}{}}
	if err := couchdb.GetDoc(inst, consts.PointerSyncs, id, &doc); err != nil && !couchdb.IsNotFoundError(err) {
		return err
	}
	doc.Type = consts.PointerSyncs
	doc.M["asOf"] = time.Now().UTC().Format(time.RFC3339Nano)
	delete(doc.M, "drive")
	if drive != "" {
		doc.M["drive"] = drive
	}
	if doc.Rev() != "" {
		return couchdb.UpdateDoc(inst, &doc)
	}
	doc.M["_id"] = id
	return couchdb.CreateNamedDocWithDB(inst, &doc)
}

// PurgeMovedOut drops the folders kept for more than a day: the move of a
// folder calls it once, before RecordMovedOutWithFolder for each pointer.
func PurgeMovedOut(inst *instance.Instance) error {
	if !config.GetConfig().PointerCommands {
		return nil
	}
	return purgeMovedOut(inst)
}

// readMovedOut reads what the move kept for the document: when it left,
// and the drive it left with its folder, if so.
func readMovedOut(inst *instance.Instance, id string) (time.Time, string, error) {
	var doc couchdb.JSONDoc
	err := couchdb.GetDoc(inst, consts.PointerSyncs, id, &doc)
	if couchdb.IsNotFoundError(err) {
		return time.Time{}, "", nil
	}
	if err != nil {
		return time.Time{}, "", err
	}
	raw, _ := doc.M["asOf"].(string)
	left, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, "", nil
	}
	drive, _ := doc.M["drive"].(string)
	return left, drive, nil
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
			raw, _ := doc.M["asOf"].(string)
			left, err := time.Parse(time.RFC3339Nano, raw)
			if strings.HasPrefix(doc.ID(), movedOutPrefix) && (err != nil || time.Since(left) > movedOutFor) {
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

// takeMovedOut drops the folder kept for the document: a move back is done
// once.
func takeMovedOut(inst *instance.Instance, id string) error {
	var doc couchdb.JSONDoc
	err := couchdb.GetDoc(inst, consts.PointerSyncs, id, &doc)
	if couchdb.IsNotFoundError(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return dropMovedOut(inst, &doc)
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
// A pointer moved with its folder goes to the root of the drive it left.
// A live pointer of the document already there (anywhere in the drive of the
// folder, or in the personal space) is kept alone.
// Another folder, or one gone, in the trash or in no known place, refuses the
// command: handleBatch then keeps the pointer on the other instance.
func (r *batchRun) applyMoveBackAcross(inst *instance.Instance, b *Batch, it *BatchItem) error {
	if _, err := r.pointerApp(inst, b.Mime); err != nil {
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
	left, drive, err := readMovedOut(inst, kept)
	if err != nil {
		return err
	}
	dirID := it.DirID
	if drive != "" {
		// Moved with its folder, which the move destroys: it comes back at
		// the root of the drive it left.
		if dirID, err = ownedDriveRoot(inst, drive); err != nil {
			return err
		}
	}
	dir, err := inst.VFS().DirByID(dirID)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: the folder is gone", errDefinitive)
	}
	if err != nil {
		return err
	}
	place, err := resolver.dirPlacement(dirID)
	if err != nil {
		return err
	} else if place == placeUnknown {
		return fmt.Errorf("%w: the folder is in no known place", errDefinitive)
	}
	if there, err := livePointerFor(inst, resolver, place, mime, it.DocExternalID, dirID); err != nil {
		return err
	} else if there {
		return takeMovedOut(inst, kept)
	}
	if left.IsZero() || time.Since(left) > movedOutFor {
		return fmt.Errorf("%w: no pointer of the document left this folder", errDefinitive)
	}
	if it.AsOf.Before(left.Add(-moveBackSkew)) {
		return fmt.Errorf("%w: the command was read before the move", errDefinitive)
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
	return takeMovedOut(inst, kept)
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
