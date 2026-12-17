package pointer

import (
	"errors"
	"os"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
)

// ScopeResolver finds and classifies live pointer candidates for one instance and batch.
// Use it from one goroutine. Recheck with a fresh resolver before writing
// and discard it after a mutation.
// Placement neither identifies a pointer nor grants permission to change it.
type ScopeResolver struct {
	inst  *instance.Instance
	roots *sharing.OwnedDriveRoots
}

// NewScopeResolver loads owned drive roots once for the batch.
func NewScopeResolver(inst *instance.Instance) (*ScopeResolver, error) {
	roots, err := sharing.LoadOwnedDriveRoots(inst)
	if err != nil {
		return nil, err
	}
	return &ScopeResolver{inst: inst, roots: roots}, nil
}

// FileScope distinguishes owned directory drives from personal space.
// Legacy Cozy-to-Cozy sharing does not change placement. Trash, reserved
// sharing folders and single-file drive roots are ineligible. A missing
// folder or ancestor returns vfs.ErrParentDoesNotExist.
func (r *ScopeResolver) FileScope(file *vfs.FileDoc) (scope string, ok bool, err error) {
	if file.Trashed || file.RestorePath != "" || r.roots.IsFileDriveRoot(file.ID()) {
		return "", false, nil
	}
	scope, err = r.dirScope(file.DirID)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, vfs.ErrParentDoesNotExist
	}
	if errors.Is(err, sharing.ErrTrashedFile) || errors.Is(err, sharing.ErrReservedSharingFolder) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return scope, true, nil
}

func (r *ScopeResolver) dirScope(dirID string) (string, error) {
	driveIDs, err := r.roots.DriveIDsContaining(dirID)
	if err != nil {
		return "", err
	}
	if len(driveIDs) > 0 {
		return ScopeDrive, nil
	}
	return ScopePersonal, nil
}
