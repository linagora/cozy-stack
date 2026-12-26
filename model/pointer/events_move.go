package pointer

import (
	"errors"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

// MovedToAnotherFolder tells if a write moved a pointer that holds the
// identity of a document to another folder, out of the trash. The app of
// its document then learns the drive it left and the one it entered. Across
// instances, the folder is always another one, even when both are the root.
func MovedToAnotherFolder(old, file *vfs.FileDoc, acrossInstances bool) bool {
	return !file.Trashed && (acrossInstances || file.DirID != old.DirID) && isRenamePointer(file.Pointer)
}

// decideMove gives the event of a pointer moved to the instance, from one of
// its folders or from another instance of the stack, the closest drive it
// left and the one it entered. It is decided by the job, out of the
// request and again on a retry. It tells false when the move keeps the
// pointer in the same drive, or out of any, since nothing changes for the
// app then, and when one of the folders is in no known place, since the
// drive cannot be told.
func decideMove(inst *instance.Instance, msg *eventMessage) (bool, error) {
	roots, err := sharing.LoadOwnedDriveRoots(inst)
	if couchdb.IsNoDatabaseError(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// The root of a single-file drive takes its drive with it.
	if roots.IsFileDriveRoot(msg.Data.ID) {
		return false, nil
	}
	// From another instance of the stack, the folder left is read there.
	leftRoots := roots
	if from := msg.Data.From.Instance; from != "" && from != inst.Domain {
		source, err := lifecycle.GetInstance(from)
		if errors.Is(err, instance.ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		leftRoots, err = sharing.LoadOwnedDriveRoots(source)
		if couchdb.IsNoDatabaseError(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	left, err := leftRoots.ClosestDriveIDContaining(msg.Data.From.DirID)
	if inNoKnownPlace(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	arrived, err := roots.ClosestDriveIDContaining(msg.Data.DirID)
	if inNoKnownPlace(err) || (err == nil && arrived == left) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	msg.Data.From.DriveID = left
	msg.Data.DriveID, msg.Data.DriveName = "", ""
	if arrived != "" {
		s, err := sharing.FindSharing(inst, arrived)
		if err != nil {
			return false, err
		}
		msg.Data.DriveID, msg.Data.DriveName = s.SID, s.Description
	}
	return true, nil
}
