package sharing

import (
	"errors"
	"fmt"
	"os"
	"slices"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/couchdb/mango"
)

// ErrTrashedFile means current ancestry cannot establish the original location.
var ErrTrashedFile = errors.New("file or ancestor in trash")

// ErrMalformedDrive means an owned drive has no valid directory root rule or type.
var ErrMalformedDrive = errors.New("malformed owned drive")

// OwnedDriveRoots indexes active owned drives by their root folder or file ID.
// It describes placement, not access: a folder outside these drives can
// still be shared. Use it from one goroutine for one batch, then discard it.
// Cached ancestry does not track concurrent changes; load a fresh resolver
// to recheck placement before mutating, and discard it after a mutation.
type OwnedDriveRoots struct {
	index     vfs.Indexer
	byRoot    map[string][]string
	fileRoots map[string]bool
	ancestry  map[string]*ownedDriveChain
}

// Keep one link per drive root or folder with sharing references.
// Descendants share the verified suffix instead of copying it.
type ownedDriveChain struct {
	ids    []string
	refs   []string
	parent *ownedDriveChain
}

// LoadOwnedDriveRoots reads the owner's sharing rules, not the references
// on files. ListDrives returns at most 1000 drives; a partial list would
// make folders in the remaining drives appear to be outside all drives.
func LoadOwnedDriveRoots(inst *instance.Instance) (*OwnedDriveRoots, error) {
	req := &couchdb.FindRequest{
		UseIndex: "active",
		Selector: mango.And(
			mango.Equal("active", true),
			mango.Equal("drive", true),
			mango.Equal("owner", true),
		),
		Fields: []string{"_id", "drive_root_type", "rules"},
		Limit:  100,
	}
	roots := &OwnedDriveRoots{
		index:     vfs.NewCouchdbIndexer(inst),
		byRoot:    make(map[string][]string),
		fileRoots: make(map[string]bool),
		ancestry:  make(map[string]*ownedDriveChain),
	}
	for {
		var page []Sharing
		res, err := couchdb.FindDocsRaw(inst, consts.Sharings, req, &page)
		if err != nil {
			return nil, err
		}
		for _, s := range page {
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
		if res.Bookmark == "" || res.Bookmark == req.Bookmark {
			return nil, errors.New("cannot advance through owned drives")
		}
		req.Bookmark = res.Bookmark
	}
}

// IsFileDriveRoot reports whether a single-file drive names this file in its rule.
func (roots *OwnedDriveRoots) IsFileDriveRoot(fileID string) bool {
	return roots.fileRoots[fileID]
}

// DriveIDsContaining returns the sorted IDs of all indexed drives containing
// dirID, including drives rooted at dirID itself. It follows parent IDs so a
// folder recreated at the same path does not inherit the previous drive.
// A missing dirID returns os.ErrNotExist, a missing ancestor returns
// vfs.ErrParentDoesNotExist, and a trashed folder or ancestor returns ErrTrashedFile.
func (roots *OwnedDriveRoots) DriveIDsContaining(dirID string) ([]string, error) {
	ids, _, err := roots.walk(dirID)
	return ids, err
}

// FileSharingIDs returns enclosing drive IDs and sharing IDs referenced by a
// file and its parents. References alone do not prove active membership.
func (roots *OwnedDriveRoots) FileSharingIDs(file *vfs.FileDoc) (driveIDs, referencedSharingIDs []string, err error) {
	if file.Trashed || file.RestorePath != "" {
		return nil, nil, ErrTrashedFile
	}
	driveIDs, referencedSharingIDs, err = roots.walk(file.DirID)
	if err != nil {
		return nil, nil, err
	}
	return driveIDs, appendSharingRefs(referencedSharingIDs, file.ReferencedBy), nil
}

func appendSharingRefs(ids []string, refs []couchdb.DocReference) []string {
	for _, ref := range refs {
		if ref.Type == consts.Sharings {
			ids = append(ids, ref.ID)
		}
	}
	return ids
}

func (roots *OwnedDriveRoots) walk(dirID string) ([]string, []string, error) {
	var chain *ownedDriveChain
	var path []*vfs.DirDoc
	seen := make(map[string]bool)
	for id := dirID; ; {
		if id == consts.TrashDirID {
			return nil, nil, ErrTrashedFile
		}
		if cached, ok := roots.ancestry[id]; ok {
			chain = cached
			break
		}
		if seen[id] {
			return nil, nil, vfs.ErrIllegalPath
		}
		seen[id] = true
		dir, err := roots.index.DirByID(id)
		if err != nil {
			if id != dirID && errors.Is(err, os.ErrNotExist) {
				return nil, nil, vfs.ErrParentDoesNotExist
			}
			return nil, nil, err
		}
		if dir.RestorePath != "" {
			return nil, nil, ErrTrashedFile
		}
		path = append(path, dir)
		if id == consts.RootDirID {
			break
		}
		id = dir.DirID
	}

	// Cache only paths with a verified suffix all the way to the root.
	for i := len(path) - 1; i >= 0; i-- {
		dir := path[i]
		ids := roots.byRoot[dir.ID()]
		refs := appendSharingRefs(nil, dir.ReferencedBy)
		if len(ids) != 0 || len(refs) != 0 {
			chain = &ownedDriveChain{ids: ids, refs: refs, parent: chain}
		}
		roots.ancestry[dir.ID()] = chain
	}
	var ids, refs []string
	for ; chain != nil; chain = chain.parent {
		ids = append(ids, chain.ids...)
		refs = append(refs, chain.refs...)
	}
	slices.Sort(ids)
	return ids, refs, nil
}
