package pointer

import (
	"errors"
	"fmt"
	"os"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/lock"
)

// Outcome is what an item did.
type Outcome string

// The outcomes of an item.
const (
	Done  Outcome = "ok"
	Stale Outcome = "stale"
	Gone  Outcome = "gone"
)

// errDefinitive marks an item that a redelivery cannot fix.
var errDefinitive = errors.New("definitive")

// pointerLock is the lock of the pointer commands of an instance; replaced by
// the tests.
var pointerLock = func(inst *instance.Instance) lock.ErrorRWLocker {
	return config.Lock().ReadWrite(inst, "pointers")
}

// permanentVFSErrors are the answers of the VFS that a redelivery cannot change.
var permanentVFSErrors = []error{
	vfs.ErrParentDoesNotExist, vfs.ErrParentInTrash, vfs.ErrForbiddenDocMove,
	vfs.ErrIllegalFilename, vfs.ErrIllegalPath, vfs.ErrIllegalMime, vfs.ErrFileInTrash, os.ErrExist,
}

// Apply applies one item, under a lock on its document on its instance. An
// error it returns is definitive when a redelivery cannot fix it.
func Apply(b *Batch, it *Item) (Outcome, error) {
	if !config.PointerPreview() {
		return "", fmt.Errorf("%w: pointer commands disabled", errDefinitive)
	}
	outcome, err := apply(b, it)
	return outcome, permanentOrNot(err)
}

// permanentOrNot marks as definitive an error of the VFS a redelivery cannot change.
func permanentOrNot(err error) error {
	for _, permanent := range permanentVFSErrors {
		if errors.Is(err, permanent) && !errors.Is(err, errDefinitive) {
			return fmt.Errorf("%w: %w", errDefinitive, err)
		}
	}
	return err
}

func apply(b *Batch, it *Item) (Outcome, error) {
	if err := it.check(b); err != nil {
		return "", fmt.Errorf("%w: %s", errDefinitive, err)
	}
	inst, err := lifecycle.GetInstance(it.Instance)
	if err != nil {
		if errors.Is(err, instance.ErrNotFound) {
			return "", fmt.Errorf("%w: unknown instance %s", errDefinitive, it.Instance)
		}
		return "", err
	}
	if it.Op == OpSync {
		return "", fmt.Errorf("%w: sync is not wired", errDefinitive)
	}
	if it.Op == OpEnsure && it.DirID != "" {
		// The folder may be gone (deleted meanwhile, or lost): the pointer goes
		// to its fallback, or stays out of it
		if _, err := inst.VFS().DirByID(it.DirID); err != nil {
			if !os.IsNotExist(err) && !couchdb.IsNotFoundError(err) {
				return "", err
			}
			// A folder of a shared drive, as the Drive of a member shows it: the
			// pointer goes to the drive, on its owner, if the member writes to it
			if owner := sharing.OwnerOfDriveDir(inst, it.DirID); owner != "" && it.Member == "" {
				redirected := *it
				// The fileId names a file of this instance, none of the owner
				redirected.Instance, redirected.Member, redirected.Role, redirected.FileID = owner, inst.Domain, "", ""
				if redirected.Fallback == nil && b.Folder != "" {
					redirected.Fallback = &Fallback{Instance: inst.Domain, Folder: b.Folder}
				}
				return apply(b, &redirected)
			}
			log.WithDomain(inst.Domain).Warnf("ensure %s: folder %s is gone", it.ExternalID, it.DirID)
			if it.Fallback != nil {
				return applyFallback(b, it)
			}
			if b.Folder == "" {
				return "", fmt.Errorf("%w: the folder %s is gone, and the batch names none", errDefinitive, it.DirID)
			}
			it.DirID, it.Member, it.Scope, it.Proof = "", "", "", ""
		}
	}
	if it.Op == OpEnsure && it.Member != "" && it.DirID != "" {
		if sharing.WritableDriveOfDir(inst, it.DirID, it.Member) == "" {
			if it.Fallback == nil {
				return "", fmt.Errorf("%w: %s writes in no drive of %s holding %s", errDefinitive, it.Member, it.Instance, it.DirID)
			}
			return applyFallback(b, it)
		}
	}
	// One lock per instance: the locks are never freed in memory, and one per
	// document would grow with the pointers the night touches
	mu := pointerLock(inst)
	if err := mu.Lock(); err != nil {
		return "", err
	}
	defer mu.Unlock()

	at, err := it.lookupPlace(inst)
	if err != nil {
		return "", err
	}
	file, err := find(inst, b.Mime, it.FileID, it.ExternalID, at)
	if err != nil {
		return "", err
	}
	if stale, err := staleByMark(inst, b, it, file, at); err != nil || stale {
		return Stale, err
	}
	if file != nil && olderThanApplied(file, it.AsOf) {
		return Stale, nil
	}
	switch it.Op {
	case OpEnsure:
		if file == nil && it.OnlyIfExists {
			return Gone, nil
		}
		// A trash or a restore made since the read wins: its own event follows
		if file != nil && it.Trashed != nil && *it.Trashed != file.Trashed && !changedSince(file, it.AsOf) {
			if file, err = trashOrRestore(inst, b, it, file, *it.Trashed); err != nil {
				return "", err
			}
		}
		_, err = Ensure(inst, b, it, file)
		return Done, err
	case OpRemove:
		if file == nil {
			return Gone, nil
		}
		if it.guarded && changedSince(file, it.AsOf) {
			return Stale, nil
		}
		markWrite(inst, file, b.App, it.AsOf)
		return Done, inst.VFS().DestroyFile(file)
	case OpTrash, OpRestore:
		if file == nil {
			return Gone, nil
		}
		if (it.Op == OpTrash) == file.Trashed {
			return Done, nil
		}
		_, err = trashOrRestore(inst, b, it, file, it.Op == OpTrash)
		return Done, err
	}
	return "", fmt.Errorf("%w: unknown op %q", errDefinitive, it.Op)
}

func trashOrRestore(inst *instance.Instance, b *Batch, it *Item, file *vfs.FileDoc, trash bool) (*vfs.FileDoc, error) {
	markWrite(inst, file, b.App, it.AsOf)
	if trash {
		return vfs.TrashFile(inst.VFS(), file)
	}
	return vfs.RestoreFile(inst.VFS(), file)
}

// applyFallback applies an ensure to its fallback instance and folder.
func applyFallback(b *Batch, it *Item) (Outcome, error) {
	fb := *it
	// The fileId names a file of the first instance: on the fallback one the
	// pointer is found by its externalId, else each redelivery would write one more
	fb.Instance, fb.DirID, fb.Member, fb.Scope, fb.Fallback, fb.FileID, fb.Proof = it.Fallback.Instance, "", "", "", nil, "", ""
	fbBatch := *b
	fbBatch.Folder = it.Fallback.Folder
	return apply(&fbBatch, &fb)
}
