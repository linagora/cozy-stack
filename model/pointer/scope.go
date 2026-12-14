package pointer

import (
	"errors"
	"slices"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

// ScopeResolver classifies live pointer candidates for one instance and batch.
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

// FileScope returns ScopePersonal or ScopeDrive for a live file. An empty
// scope belongs to neither: received copies and trashed files must not be
// reconciled against the owner's personal list. Errors invalidate the result.
func (r *ScopeResolver) FileScope(file *vfs.FileDoc) (string, error) {
	drives, refs, err := r.roots.LiveFileRoots(file)
	if errors.Is(err, sharing.ErrTrashedFile) {
		return "", nil
	}
	if err != nil {
		return "", err
	}

	// A replica can outlive a move out of its shared folder. Check replication
	// state as well as references on the file and its current ancestors.
	var shared sharing.SharedRef
	err = couchdb.GetDoc(r.inst, consts.Shared, consts.Files+"/"+file.ID(), &shared)
	if err != nil && !couchdb.IsNotFoundError(err) {
		return "", err
	}
	for id, info := range shared.Infos {
		// Removed also marks a move outside the rule, not a change of owner.
		if !info.Dissociated {
			refs = append(refs, id)
		}
	}
	if len(refs) > 0 {
		slices.Sort(refs)
		refs = slices.Compact(refs)
		shares, err := sharing.FindSharings(r.inst, refs)
		if err != nil {
			return "", err
		}
		if len(shares) != len(refs) {
			return "", errors.New("incomplete sharing lookup")
		}
		excluded := false
		for _, s := range shares {
			if s == nil {
				return "", errors.New("missing sharing")
			}
			if !s.Active {
				continue
			}
			if !s.Owner {
				excluded = true
			} else if s.Drive && s.HasFileDriveRoot() {
				root, err := s.DriveRootID()
				if err != nil {
					return "", err
				}
				excluded = excluded || root == file.ID()
			}
		}
		if excluded {
			return "", nil
		}
	}
	if len(drives) > 0 {
		return ScopeDrive, nil
	}
	return ScopePersonal, nil
}
