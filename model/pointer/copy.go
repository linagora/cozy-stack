package pointer

import (
	"fmt"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/gofrs/uuid/v5"
)

// PendingCopy is the identity a copy of a pointer takes until the app of its
// document makes the document of the copy: the document copied, marked as
// the origin of the copy, with no role: the role of the source is not the
// one of the person who copies. It is nil for a file without identity, and
// without pointers.commands, since no app would take the copy in.
func PendingCopy(src *vfs.FileDoc) *vfs.Pointer {
	if !config.GetConfig().PointerCommands || src.Pointer == nil || src.Pointer.ExternalID == "" {
		return nil
	}
	return &vfs.Pointer{ExternalID: src.Pointer.ExternalID, CopyOf: src.Pointer.ExternalID}
}

func isPendingCopy(identity *vfs.Pointer) bool {
	return identity != nil && identity.ExternalID != "" && identity.CopyOf != ""
}

// tellCopyDrive names in the event of a copy the drive it was made in, for
// the app to give that drive the document of the copy. It tells false for a
// copy in no known place: its commands would be ignored, and Docs would make
// a document nothing points to.
func tellCopyDrive(inst *instance.Instance, msg *eventMessage) (bool, error) {
	resolver, err := NewScopeResolver(inst)
	if couchdb.IsNoDatabaseError(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	switch place, err := resolver.dirPlacement(msg.Data.DirID); {
	case err != nil:
		return false, err
	case place == placeUnknown:
		return false, nil
	case place == placePersonal:
		return true, nil
	}
	id, err := resolver.roots.ClosestDriveIDContaining(msg.Data.DirID)
	if inNoKnownPlace(err) || (err == nil && id == "") {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	s, err := sharing.FindSharing(inst, id)
	if err != nil {
		return false, err
	}
	msg.Data.DriveID, msg.Data.DriveName = s.SID, s.Description
	return true, nil
}

// applyPendingCopy applies the commands the side service sends for a copy
// waiting for its own document: an ensure of the document the app made
// takes the copy in, and a trash or a remove under the document copied gets
// rid of a copy the app refused. The identity is taken in whatever the
// person did meanwhile, or the copy would open the original for good; only
// a name the person gave stays. A trash keeps the copy a copy.
func applyPendingCopy(inst *instance.Instance, resolver *ScopeResolver, place placement, b *Batch, it *BatchItem, file *vfs.FileDoc) error {
	if file.Mime != b.Mime {
		return fmt.Errorf("%w: the file holds no such document", errDefinitive)
	}
	switch it.Op {
	case OpEnsure:
		// Under the document copied, it would become the original.
		if it.DirID != "" || it.DocExternalID == file.Pointer.ExternalID {
			return fmt.Errorf("%w: a copy takes in a document of its own only", errDefinitive)
		}
		if room, err := makeRoomForCopy(inst, resolver, place, b, it.DocExternalID, file); err != nil || !room {
			return err
		}
		item := *it
		// The one who copies owns the copy.
		if item.Role == "" {
			item.Role = "owner"
		}
		if changedSince(file, it.AsOf) {
			item.Name = file.DocName
		}
		return updatePointer(inst, b, &item, file)
	case OpRemove, OpTrash:
		if file.Pointer.ExternalID != it.DocExternalID {
			return fmt.Errorf("%w: the file holds no such document", errDefinitive)
		}
		if it.Op == OpRemove {
			return removePointer(inst, file)
		}
		if file.Trashed {
			return nil
		}
		markWrite(inst, b, file, *file.Pointer)
		// Dated like the other writes of the stack: when the service read it.
		at := it.AsOf.UTC()
		file.CozyMetadata.TrashedAt = &at
		_, err := vfs.TrashFile(inst.VFS(), file)
		return err
	}
	return fmt.Errorf("%w: unknown op %q", errDefinitive, it.Op)
}

// makeRoomForCopy tells if a copy can take in the document: Docs makes a new
// document for each copy, so the only pointer of it that can come first is
// the one the stack made when the reconciliation of the new document came
// before the take-in. That one gives way to the copy, untouched or in the
// trash (restored, it would make two). Renamed or moved by the person, into
// the drive of the copy too, it stays, and the take-in changes nothing, as
// for a file changed in Drive
// since the read. A pointer of the document from before the copy, where the
// copy is (anywhere in the personal space, or in the drive of the copy),
// refuses the take-in: two files would point to it.
func makeRoomForCopy(inst *instance.Instance, resolver *ScopeResolver, place placement, b *Batch, docExternalID string, file *vfs.FileDoc) (bool, error) {
	personal, err := resolver.PersonalPointers(file.Mime, docExternalID)
	if err != nil {
		return false, err
	}
	var made []*vfs.FileDoc
	kept := false
	for _, f := range personal {
		if !madeAfter(b, f, file.CreatedAt.Add(-moveBackSkew)) {
			if place == placePersonal {
				return false, fmt.Errorf("%w: the person has a pointer of this document", errDefinitive)
			}
			continue
		}
		if untouched, err := untouchedPointer(inst, f); err != nil {
			return false, err
		} else if reconciled(f) && (untouched || f.Trashed) {
			made = append(made, f)
		} else {
			kept = true
		}
	}
	if place == placeDrive {
		// The personal pointers stay beside a copy in a drive; only one the
		// person moved into its drive keeps the copy out.
		kept = false
		drive, err := resolver.roots.ClosestDriveIDContaining(file.DirID)
		if err != nil {
			return false, err
		}
		there, err := resolver.FindTrustedByExternalID(file.Mime, docExternalID, ScopeDrive)
		if err != nil {
			return false, err
		}
		for _, f := range there {
			if f.Trashed {
				continue
			}
			if in, err := resolver.roots.ClosestDriveIDContaining(f.DirID); inNoKnownPlace(err) || (err == nil && in != drive) {
				continue
			} else if err != nil {
				return false, err
			}
			if !madeAfter(b, f, file.CreatedAt.Add(-moveBackSkew)) || !reconciled(f) {
				return false, fmt.Errorf("%w: the drive has a pointer of this document", errDefinitive)
			}
			kept = true
		}
	}
	if kept {
		return false, nil
	}
	for _, f := range made {
		if err := removePointer(inst, f); err != nil {
			return false, err
		}
	}
	return true, nil
}

// madeAfter tells if the stack made the pointer for the app after the time.
// It dates a pointer it makes with the asOf of the command.
func madeAfter(b *Batch, f *vfs.FileDoc, at time.Time) bool {
	return f.CozyMetadata != nil && f.CozyMetadata.CreatedByApp == b.App && !f.CozyMetadata.CreatedAt.Before(at)
}

// reconciled tells if the stack wrote the pointer under the first ID drawn
// from its document, as the reconciliation does. A creation from a folder
// of a drive, or a move back across instances, writes another one; a
// creation from a personal folder writes that one too, and only the bound
// on the time keeps an older one.
func reconciled(f *vfs.FileDoc) bool {
	return f.ID() == uuid.NewV5(pointerNamespace, f.Mime+"\x00"+f.Pointer.ExternalID).String()
}

// untouchedPointer tells if no route wrote the pointer since the stack made
// it, empty: the routes date cozyMetadata.updatedAt at their write, the
// stack keeps the asOf it made it with, which can be ahead of its clock.
func untouchedPointer(inst *instance.Instance, f *vfs.FileDoc) (bool, error) {
	if f.CozyMetadata == nil || f.Trashed || f.ByteSize != 0 || !f.CozyMetadata.UpdatedAt.Equal(f.CozyMetadata.CreatedAt) {
		return false, nil
	}
	versions, err := vfs.VersionsFor(inst, f.ID())
	return len(versions) == 0, err
}
