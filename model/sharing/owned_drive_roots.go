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
	return roots.walk(dirID, nil)
}

// LiveFileRoots returns enclosing drive IDs and sharing references from a
// file and its parents. References alone do not prove active membership.
func (roots *OwnedDriveRoots) LiveFileRoots(file *vfs.FileDoc) ([]string, []string, error) {
	if file.Trashed || file.RestorePath != "" {
		return nil, nil, ErrTrashedFile
	}
	var refs []string
	collect := func(references []couchdb.DocReference) {
		for _, ref := range references {
			if ref.Type == consts.Sharings {
				refs = append(refs, ref.ID)
			}
		}
	}
	collect(file.ReferencedBy)
	ids, err := roots.walk(file.DirID, func(dir *vfs.DirDoc) {
		collect(dir.ReferencedBy)
	})
	if err != nil {
		return nil, nil, err
	}
	return ids, refs, nil
}

func (roots *OwnedDriveRoots) walk(dirID string, visit func(*vfs.DirDoc)) ([]string, error) {
	var chain *ownedDriveChain
	var path []string
	seen := make(map[string]bool)
	for id := dirID; ; {
		if id == consts.TrashDirID {
			return nil, ErrTrashedFile
		}
		// Cached drive IDs do not include sharing references on ancestors.
		if cached, ok := roots.ancestry[id]; visit == nil && ok {
			chain = cached
			break
		}
		if seen[id] {
			return nil, vfs.ErrIllegalPath
		}
		seen[id] = true
		dir, err := roots.index.DirByID(id)
		if err != nil {
			if id != dirID && errors.Is(err, os.ErrNotExist) {
				return nil, vfs.ErrParentDoesNotExist
			}
			return nil, err
		}
		if dir.RestorePath != "" {
			return nil, ErrTrashedFile
		}
		if visit != nil {
			visit(dir)
		}
		path = append(path, id)
		if id == consts.RootDirID {
			break
		}
		id = dir.DirID
	}

	// Cache only paths with a verified suffix all the way to the root.
	for i := len(path) - 1; i >= 0; i-- {
		id := path[i]
		if ids := roots.byRoot[id]; len(ids) != 0 {
			chain = &ownedDriveChain{ids: ids, parent: chain}
		}
		if visit == nil {
			roots.ancestry[id] = chain
		}
	}
	var ids []string
	for ; chain != nil; chain = chain.parent {
		ids = append(ids, chain.ids...)
	}
	slices.Sort(ids)
	return ids, nil
}
