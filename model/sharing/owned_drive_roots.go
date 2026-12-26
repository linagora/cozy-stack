package sharing

import (
	"errors"
	"fmt"
	"os"
	"path"
	"slices"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/couchdb/mango"
)

// ErrTrashedFile means current ancestry cannot establish the original location.
var ErrTrashedFile = errors.New("file or ancestor in trash")

// ErrReservedSharingFolder identifies a reserved sharing folder outside pointer placement.
var ErrReservedSharingFolder = errors.New("reserved sharing folder")

// ErrMalformedDrive means an owned drive has no valid directory root rule or type.
var ErrMalformedDrive = errors.New("malformed owned drive")

// OwnedDriveRoots indexes active owned drives by their root folder or file ID.
// It describes placement, not access: a folder outside these drives can
// still be shared. Use it from one goroutine for one batch, then discard it.
// Cached ancestry does not track concurrent changes; load a fresh resolver
// to recheck placement before mutating, and discard it after a mutation.
type OwnedDriveRoots struct {
	dirByID   func(string) (*vfs.DirDoc, error)
	byRoot    map[string][]string
	fileRoots map[string]bool
	ancestry  map[string]cachedDriveDirectory
	drives    map[string]bool
}

// Each link represents one drive root. Descendants share their ancestors'
// links instead of storing a copy of the drive IDs for every folder.
type ownedDriveChain struct {
	ids    []string
	parent *ownedDriveChain
}

// LoadOwnedDriveRoots reads the owner's sharing rules, not the references
// on files. ListDrives returns at most 1000 drives; a partial list would
// make folders in the remaining drives appear to be outside all drives.
func LoadOwnedDriveRoots(inst *instance.Instance) (*OwnedDriveRoots, error) {
	req := &couchdb.FindRequest{
		UseIndex: "_all_docs",
		Sort:     mango.SortBy{{Field: "_id", Direction: mango.Asc}},
		Fields:   []string{"_id", "drive_root_type", "rules"},
		Limit:    100,
	}
	roots := &OwnedDriveRoots{
		dirByID:   driveDirectoryReader(inst),
		byRoot:    make(map[string][]string),
		fileRoots: make(map[string]bool),
		ancestry:  make(map[string]cachedDriveDirectory),
		drives:    make(map[string]bool),
	}
	// A bookmark can skip a drive if the last sharing in the prior page
	// disappears. The exclusive _id range still starts at its successor.
	after := ""
	for {
		req.Selector = mango.And(
			mango.Gt("_id", after),
			mango.Equal("active", true),
			mango.Equal("drive", true),
			mango.Equal("owner", true),
		)
		var page []Sharing
		if err := couchdb.FindDocsUnoptimized(inst, consts.Sharings, req, &page); err != nil {
			return nil, err
		}
		if page == nil {
			return nil, errors.New("owned drive page has no document array")
		}
		for _, s := range page {
			if s.SID <= after {
				return nil, errors.New("owned drive page is not ordered by increasing sharing ID")
			}
			after = s.SID
			roots.drives[s.SID] = true
			id, err := s.DriveRootID()
			if s.HasFileDriveRoot() {
				if err == nil && id != "" {
					roots.fileRoots[id] = true
				}
				continue
			}
			if err != nil || id == "" || !s.HasDirectoryDriveRoot() {
				return nil, fmt.Errorf("%w: %q", ErrMalformedDrive, s.SID)
			}
			roots.byRoot[id] = append(roots.byRoot[id], s.SID)
		}
		if len(page) < req.Limit {
			return roots, nil
		}
	}
}

// IncludeDrive counts a drive of the owner that is no longer active, as a
// drive being removed whose members are told. Call it before any lookup.
func (roots *OwnedDriveRoots) IncludeDrive(s *Sharing) {
	if !s.Owner || !s.Drive || roots.drives[s.SID] {
		return
	}
	id, err := s.DriveRootID()
	if err != nil || id == "" {
		return
	}
	roots.drives[s.SID] = true
	if s.HasFileDriveRoot() {
		roots.fileRoots[id] = true
	} else if s.HasDirectoryDriveRoot() {
		roots.byRoot[id] = append(roots.byRoot[id], s.SID)
	}
}

// OwnsDrive tells if the sharing is an active drive the instance owns.
func (roots *OwnedDriveRoots) OwnsDrive(sharingID string) bool {
	return roots.drives[sharingID]
}

// IsDirectoryDriveRoot checks a directory in an already verified parent chain.
func (roots *OwnedDriveRoots) IsDirectoryDriveRoot(id string) bool {
	return len(roots.byRoot[id]) != 0
}

// IsFileDriveRoot reports whether a single-file drive names this file in its rule.
func (roots *OwnedDriveRoots) IsFileDriveRoot(fileID string) bool {
	return roots.fileRoots[fileID]
}

// DriveIDsContaining returns the sorted IDs of all indexed drives containing
// dirID, including drives rooted at dirID itself. It follows parent IDs so a
// folder recreated at the same path does not inherit the previous drive.
// A missing dirID returns os.ErrNotExist, a missing ancestor returns
// vfs.ErrParentDoesNotExist. Trash and reserved sharing folders return
// ErrTrashedFile and ErrReservedSharingFolder respectively. An inconsistent
// path or parent chain outside those folders returns vfs.ErrIllegalPath.
func (roots *OwnedDriveRoots) DriveIDsContaining(dirID string) ([]string, error) {
	chain, err := roots.chainContaining(dirID)
	if err != nil {
		return nil, err
	}
	var ids []string
	for ; chain != nil; chain = chain.parent {
		ids = append(ids, chain.ids...)
	}
	slices.Sort(ids)
	return ids, nil
}

// ClosestDriveIDContaining returns the ID of the drive whose root is the
// closest above dirID, or dirID itself, and "" when it is in none. Of the
// drives on one root, it is the first ID. Errors are those of
// DriveIDsContaining.
func (roots *OwnedDriveRoots) ClosestDriveIDContaining(dirID string) (string, error) {
	chain, err := roots.chainContaining(dirID)
	if err != nil || chain == nil {
		return "", err
	}
	return slices.Min(chain.ids), nil
}

// chainContaining returns the drives containing dirID, closest root first.
func (roots *OwnedDriveRoots) chainContaining(dirID string) (*ownedDriveChain, error) {
	dirs, chain, err := ancestryUntilCached(roots.dirByID, dirID, roots.ancestry)
	if err != nil {
		return nil, err
	}
	// Only cache a path after verifying every link up to the root.
	for i := len(dirs) - 1; i >= 0; i-- {
		dir := dirs[i]
		if ids := roots.byRoot[dir.ID()]; len(ids) != 0 {
			chain = &ownedDriveChain{ids: ids, parent: chain}
		}
		roots.ancestry[dir.ID()] = cachedDriveDirectory{path: dir.Fullpath, chain: chain}
	}
	return chain, nil
}

type cachedDriveDirectory struct {
	path  string
	chain *ownedDriveChain
}

// DriveDirectoryAncestry reads a fresh chain, from dirID to the VFS root
// inclusive. Even a drive root can have a missing or trashed parent.
func DriveDirectoryAncestry(inst *instance.Instance, dirID string) ([]*vfs.DirDoc, error) {
	dirs, _, err := ancestryUntilCached(driveDirectoryReader(inst), dirID, nil)
	return dirs, err
}

func driveDirectoryReader(inst *instance.Instance) func(string) (*vfs.DirDoc, error) {
	return func(id string) (*vfs.DirDoc, error) {
		var dir vfs.DirDoc
		err := couchdb.GetDoc(inst, consts.Files, id, &dir)
		if err != nil {
			if couchdb.IsNotFoundError(err) && !couchdb.IsNoDatabaseError(err) {
				return nil, os.ErrNotExist
			}
			return nil, err
		}
		if dir.Type != consts.DirType {
			return nil, os.ErrNotExist
		}
		return &dir, nil
	}
}

// Return the uncached prefix and any drive chain inherited from its parent.
func ancestryUntilCached(dirByID func(string) (*vfs.DirDoc, error), dirID string, cache map[string]cachedDriveDirectory) ([]*vfs.DirDoc, *ownedDriveChain, error) {
	var dirs []*vfs.DirDoc
	var invalidPath bool
	seen := make(map[string]bool)
	for id := dirID; ; {
		switch id {
		case consts.TrashDirID:
			return nil, nil, ErrTrashedFile
		case consts.SharedWithMeDirID, consts.NoLongerSharedDirID:
			return nil, nil, ErrReservedSharingFolder
		case "":
			return nil, nil, vfs.ErrIllegalPath
		}
		if seen[id] {
			return nil, nil, vfs.ErrIllegalPath
		}
		seen[id] = true
		// A rename can change a descendant's path without changing its parent ID.
		if cached, ok := cache[id]; ok && !invalidPath && matchesParentPath(dirs, cached.path) {
			return dirs, cached.chain, nil
		}
		dir, err := dirByID(id)
		if err != nil {
			if id != dirID && errors.Is(err, os.ErrNotExist) {
				return nil, nil, vfs.ErrParentDoesNotExist
			}
			return nil, nil, err
		}
		if dir.RestorePath != "" || vfs.IsInTrash(dir.Fullpath) {
			return nil, nil, ErrTrashedFile
		}
		// Follow IDs to recognize reserved subtrees even after a partial rename.
		// An invalid chain must not use a cached suffix or be cached itself.
		invalidPath = invalidPath || !matchesParentPath(dirs, dir.Fullpath)
		dirs = append(dirs, dir)
		if id == consts.RootDirID {
			if invalidPath || dir.Fullpath != "/" || dir.DirID != "" {
				return nil, nil, vfs.ErrIllegalPath
			}
			return dirs, nil, nil
		}
		id = dir.DirID
	}
}

func matchesParentPath(dirs []*vfs.DirDoc, parentPath string) bool {
	if len(dirs) == 0 {
		return true
	}
	child := dirs[len(dirs)-1]
	return vfs.CheckFileName(child.DocName) == nil && child.Fullpath == path.Join(parentPath, child.DocName)
}
