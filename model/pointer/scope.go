package pointer

import (
	"os"
	"path"
	"strings"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
)

type place int

const (
	placePersonal place = iota
	// placeDrive: in the tree of a shared drive the instance owns, or going
	// back to it from the trash.
	placeDrive
	// placeShared: in a folder of a sharing that is not a drive, owned or
	// received: the file is a replica the other members hold too.
	placeShared
	// placeLost: in the trash with no restore path (a file of a folder put in
	// the trash), or its folder is gone.
	placeLost
	// placeUnknown: a file in the trash whose place cannot be told, on an
	// instance that owns a drive.
	placeUnknown
)

// placer tells where the files of an instance are: the roots are read once.
type placer struct {
	inst   *instance.Instance
	drives sharing.DriveRoots
	shared []string
	// sharedFiles are the files shared alone
	sharedFiles map[string]bool
}

func newPlacer(inst *instance.Instance) (*placer, error) {
	drives, err := sharing.DriveRootsOf(inst)
	if err != nil {
		return nil, err
	}
	shared, sharedFiles, err := sharing.ClassicSharingRoots(inst)
	if err != nil {
		return nil, err
	}
	return &placer{inst: inst, drives: drives, shared: shared, sharedFiles: sharedFiles}, nil
}

func under(root, p string) bool {
	return p == root || strings.HasPrefix(p, root+"/")
}

// where returns the place of a file. A failure to read it is returned, other
// than a missing folder.
func (p *placer) where(f *vfs.FileDoc) (place, error) {
	if p.sharedFiles[f.ID()] {
		return placeShared, nil
	}
	at := f.RestorePath
	if f.Trashed {
		if at == "" {
			return placeLost, nil
		}
	} else {
		switch f.DirID {
		case consts.RootDirID:
			at = path.Join("/", f.DocName)
		case consts.TrashDirID:
			at = path.Join(vfs.TrashDirName, f.DocName)
		default:
			parent, err := vfs.NewCouchdbIndexer(p.inst).DirByID(f.DirID)
			if os.IsNotExist(err) {
				return placeLost, nil
			}
			if err != nil {
				return placeUnknown, err
			}
			at = path.Join(parent.Fullpath, f.DocName)
		}
	}
	return p.ofPath(at), nil
}

// ofPath returns the place of a path: drive first, then a shared folder.
func (p *placer) ofPath(at string) place {
	for _, root := range p.drives {
		if under(root, at) {
			return placeDrive
		}
	}
	for _, root := range p.shared {
		if under(root, at) {
			return placeShared
		}
	}
	return placePersonal
}

// outOfScope tells if a sync leaves the file alone: it is not a personal
// file of the instance.
func (p *placer) outOfScope(f *vfs.FileDoc) (bool, error) {
	at, err := p.where(f)
	return at != placePersonal, err
}

// isIn tells if a lookup at a place finds the file there. A pointer in the
// trash with no place, or with no folder, is personal for a lookup: the one
// made for the document is that one.
func (p *placer) isIn(f *vfs.FileDoc, want place) (bool, error) {
	at, err := p.lookupWhere(f)
	if err != nil {
		return false, err
	}
	if want == placePersonal {
		return at == placePersonal || at == placeLost, nil
	}
	return at == want, nil
}

// lookupWhere is where for a lookup: a file of a folder put in the trash keeps
// no restore path, but the folder has one. A lookup follows the folders up to
// it, and finds the place the file was at.
func (p *placer) lookupWhere(f *vfs.FileDoc) (place, error) {
	at, err := p.where(f)
	if err != nil || at != placeLost || !f.Trashed || f.RestorePath != "" {
		return at, err
	}
	index := vfs.NewCouchdbIndexer(p.inst)
	id := f.DirID
	for i := 0; i < 128 && id != consts.TrashDirID && id != consts.RootDirID; i++ {
		dir, err := index.DirByID(id)
		if err != nil {
			if os.IsNotExist(err) {
				break
			}
			return placeUnknown, err
		}
		if dir.RestorePath != "" {
			return p.ofPath(dir.RestorePath), nil
		}
		id = dir.DirID
	}
	// The place cannot be told: with a drive on the instance, the file may be
	// its own, and no personal command may touch it
	if len(p.drives) > 0 {
		return placeUnknown, nil
	}
	return placeLost, nil
}
