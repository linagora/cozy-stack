package pointer

import (
	"os"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

// lookupPlace tells where the item looks for its pointer: in the trees of the
// shared drives the instance owns, in the folders of its other sharings, or
// among its personal pointers. An explicit scope wins, then a member, then the
// place of the dirId of an ensure.
func (it *Item) lookupPlace(inst *instance.Instance) (place, error) {
	switch {
	case it.Scope == ScopeDrive || (it.Scope == "" && it.Member != ""):
		return placeDrive, nil
	case it.Scope != "" || it.Op != OpEnsure || it.DirID == "" || it.FileID != "":
		return placePersonal, nil
	}
	dir, err := inst.VFS().DirByID(it.DirID)
	if err != nil {
		if os.IsNotExist(err) || couchdb.IsNotFoundError(err) {
			return placePersonal, nil
		}
		return placePersonal, err
	}
	where, err := newPlacer(inst)
	if err != nil {
		return placePersonal, err
	}
	return where.ofPath(dir.Fullpath), nil
}

// find returns the file an item names: by fileId when it has one, which must
// be a pointer of the document and of the mime of the batch, else a copy made
// in Drive that the service takes in. Any other file is left alone, as if it
// was not found.
func find(inst *instance.Instance, mime string, fileID, externalID string, at place) (*vfs.FileDoc, error) {
	if fileID != "" {
		file, err := inst.VFS().FileByID(fileID)
		if err == nil {
			id, _ := file.Metadata[ExternalIDKey].(string)
			if !isUnhandledCopy(file) && (id != externalID || file.Mime != mime) {
				log.WithDomain(inst.Domain).Warnf("file %s is no pointer of %s", fileID, externalID)
				return nil, nil
			}
			return file, nil
		}
		if !os.IsNotExist(err) && !couchdb.IsNotFoundError(err) {
			return nil, err
		}
		// The file the command names is gone: never another pointer of the
		// document, which a redelivered remove would destroy
		return nil, nil
	}
	return findInScope(inst, mime, externalID, at)
}

// findInScope returns the pointer of a document at a place: an instance holds
// the pointer of a document in a drive it owns, in the folder of a sharing, and
// the personal one.
func findInScope(inst *instance.Instance, mime, externalID string, at place) (*vfs.FileDoc, error) {
	all, err := findAll(inst, externalID)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	var candidates []*vfs.FileDoc
	for _, f := range all {
		if f.Mime == mime {
			candidates = append(candidates, f)
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	where, err := newPlacer(inst)
	if err != nil {
		return nil, err
	}
	for _, f := range candidates {
		in, err := where.isIn(f, at)
		if err != nil {
			return nil, err
		}
		if in {
			return f, nil
		}
	}
	return nil, nil
}
