package pointer

import (
	"errors"
	"net/url"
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

// FileScope returns ScopePersonal or ScopeDrive when ok is true. Replicas,
// single-file drive roots and trash belong to neither scope. Errors invalidate
// the result. An omitted command scope is not a match for an excluded file.
func (r *ScopeResolver) FileScope(file *vfs.FileDoc) (scope string, ok bool, err error) {
	if r.roots.IsFileDriveRoot(file.ID()) {
		return "", false, nil
	}
	drives, refs, err := r.roots.LiveFileRoots(file)
	if errors.Is(err, sharing.ErrTrashedFile) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}

	// A replica can outlive a move out of its shared folder. Check replication
	// state as well as references on the file and its current ancestors.
	var shared sharing.SharedRef
	err = couchdb.GetDoc(r.inst, consts.Shared, consts.Files+"/"+file.ID(), &shared)
	if err != nil && !couchdb.IsNotFoundError(err) {
		return "", false, err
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
			return "", false, err
		}
		if len(shares) != len(refs) {
			return "", false, errors.New("incomplete sharing lookup")
		}
		for _, s := range shares {
			if s == nil || !s.Active {
				continue
			}
			if !s.Owner {
				return "", false, nil
			}
			// A recipient can create a file in an ordinary two-way sharing.
			// Owning that sharing does not make this instance the file's origin.
			if !s.Drive && file.CozyMetadata != nil {
				origin, err := url.Parse(file.CozyMetadata.CreatedOn)
				if err == nil && origin.Host != "" && !r.inst.HasDomain(origin.Host) {
					return "", false, nil
				}
			}
		}
	}
	if len(drives) > 0 {
		return ScopeDrive, true, nil
	}
	return ScopePersonal, true, nil
}
