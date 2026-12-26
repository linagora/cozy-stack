package pointer

import (
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/gofrs/uuid/v5"
)

// movedOutFor is how long the folder a pointer left for another instance
// lets the app put it back there.
const movedOutFor = 24 * time.Hour

// RecordMovedOut keeps on the instance the folder a pointer left for another
// instance of the stack: when the app refuses the move, its side service may
// put the pointer back in that folder, and in no other.
func RecordMovedOut(inst *instance.Instance, file *vfs.FileDoc) error {
	if !isRenamePointer(file.Pointer) {
		return nil
	}
	_, err := writeAsOf(inst, movedOutID(file.Mime, file.DirID, file.Pointer.ExternalID), time.Now())
	return err
}

// movedOutID keeps the mime type, the folder and the document apart: neither
// a mime type nor a folder ID has a colon.
func movedOutID(mime, dirID, docExternalID string) string {
	return "moved-out:" + mime + ":" + dirID + ":" + docExternalID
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
// than a day ago. A folder gone, in the trash or in no known place changes
// nothing; another folder refuses the command.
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
	left, err := readAsOf(inst, movedOutID(mime, it.DirID, it.DocExternalID))
	if err != nil {
		return err
	}
	if left.IsZero() || time.Since(left) > movedOutFor {
		return fmt.Errorf("%w: no pointer of the document left this folder", errDefinitive)
	}
	dir, err := inst.VFS().DirByID(it.DirID)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	resolver, err := r.resolver(inst)
	if err != nil {
		return err
	}
	if place, err := resolver.dirPlacement(it.DirID); err != nil || place == placeUnknown {
		return err
	}
	// One pointer for one move out: a redelivery finds the one it wrote.
	id := uuid.NewV5(pointerNamespace, "back\x00"+mime+"\x00"+it.DocExternalID+"\x00"+it.DirID+"\x00"+
		left.UTC().Format(time.RFC3339Nano)).String()
	var file vfs.FileDoc
	if err := couchdb.GetDoc(inst, consts.Files, id, &file); !couchdb.IsNotFoundError(err) {
		return err
	}
	_, err = writePointer(inst, b, it, dir, id, func() (bool, error) { return true, nil })
	return err
}
