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
// Use it from one goroutine. Recheck with a fresh resolver before writing
// and discard it after a mutation: cached folders and sharings may be stale.
// Placement neither identifies a pointer nor grants permission to change it.
type ScopeResolver struct {
	inst  *instance.Instance
	roots *sharing.OwnedDriveRoots
	roles map[string]sharingRole
}

// Cache only placement decisions, not entire sharing documents.
type sharingRole uint8

const (
	irrelevant sharingRole = iota
	receivedShare
	ownedOrdinaryShare
)

// NewScopeResolver loads owned drive roots once for the batch.
func NewScopeResolver(inst *instance.Instance) (*ScopeResolver, error) {
	roots, err := sharing.LoadOwnedDriveRoots(inst)
	if err != nil {
		return nil, err
	}
	return &ScopeResolver{inst: inst, roots: roots, roles: make(map[string]sharingRole)}, nil
}

// FileScope returns ScopePersonal or ScopeDrive when ok is true. Replicas,
// single-file drive roots and trash belong to neither scope. Errors invalidate
// the result. An omitted command scope is not a match for an excluded file.
func (r *ScopeResolver) FileScope(file *vfs.FileDoc) (scope string, ok bool, err error) {
	if r.roots.IsFileDriveRoot(file.ID()) {
		return "", false, nil
	}
	driveIDs, sharingIDs, err := r.roots.FileSharingIDs(file)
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
			sharingIDs = append(sharingIDs, id)
		}
	}
	if len(sharingIDs) > 0 {
		slices.Sort(sharingIDs)
		sharingIDs = slices.Compact(sharingIDs)
		if err := r.loadRoles(sharingIDs); err != nil {
			return "", false, err
		}
		for _, id := range sharingIDs {
			switch r.roles[id] {
			case receivedShare:
				return "", false, nil
			case ownedOrdinaryShare:
				// Owning a two-way sharing does not imply creating every file.
				if file.CozyMetadata != nil {
					origin, err := url.Parse(file.CozyMetadata.CreatedOn)
					if err == nil && origin.Host != "" &&
						!r.inst.HasDomain(origin.Host) && origin.Host != r.inst.OldDomain {
						return "", false, nil
					}
				}
			}
		}
	}
	if len(driveIDs) > 0 {
		return ScopeDrive, true, nil
	}
	return ScopePersonal, true, nil
}

func (r *ScopeResolver) loadRoles(ids []string) error {
	var missing []string
	for _, id := range ids {
		if _, ok := r.roles[id]; !ok {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	sharings, err := sharing.FindSharings(r.inst, missing)
	if err != nil {
		return err
	}
	if len(sharings) != len(missing) {
		return errors.New("incomplete sharing lookup")
	}
	for i, s := range sharings {
		id := missing[i]
		switch {
		case s == nil || !s.Active || (s.Owner && s.Drive):
			r.roles[id] = irrelevant
		case !s.Owner:
			r.roles[id] = receivedShare
		default:
			r.roles[id] = ownedOrdinaryShare
		}
	}
	return nil
}
