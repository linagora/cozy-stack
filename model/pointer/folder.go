package pointer

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"

	"github.com/cozy/cozy-stack/model/app"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

var errUnsafeFolder = errors.New("cannot establish a private pointer folder")

// EnsureDocsFolder returns a candidate for a new personal document without an
// explicit destination. This snapshot is not authorization to write: the writer
// must recheck the binding and exposure under its own mutation guards.
func EnsureDocsFolder(inst *instance.Instance) (*vfs.DirDoc, error) {
	mu := config.Lock().LongOperation(inst, "pointer-folder-docs")
	if err := mu.Lock(); err != nil {
		return nil, err
	}
	defer mu.Unlock()

	manifest, err := app.GetWebappBySlug(inst, "docs")
	if err != nil {
		return nil, err
	}
	if manifest.State() != app.Ready {
		return nil, errUnsafeFolder
	}

	var binding couchdb.JSONDoc
	err = couchdb.GetDoc(inst, consts.PointerFolders, "docs", &binding)
	switch {
	case err == nil:
		binding.Type = consts.PointerFolders
		id, ok := binding.M["directory_id"].(string)
		if ok && id == "" {
			break
		}
		if !ok || id == consts.RootDirID {
			return nil, errUnsafeFolder
		}
		dir, err := inst.VFS().DirByID(id)
		if err != nil {
			return nil, err
		}
		shared, err := folderShared(inst, dir)
		if err != nil {
			return nil, err
		}
		if !shared {
			return dir, nil
		}
		// Detach even if the replacement cannot be created.
		binding.M["directory_id"] = ""
		if err = couchdb.UpdateDoc(inst, &binding); err != nil {
			return nil, err
		}
	case couchdb.IsNotFoundError(err) && !couchdb.IsDeletedError(err):
		binding = couchdb.JSONDoc{Type: consts.PointerFolders, M: map[string]interface{}{"_id": "docs"}}
	default:
		return nil, err
	}

	name := manifest.MagicFolderName(inst.Locale)
	if !validFolder(manifest.MagicFolderName("")) || !validFolder(name) {
		return nil, errUnsafeFolder
	}
	fs := inst.VFS()

	// Never adopt a pre-existing directory, even with matching public references.
	for suffix := 0; suffix < 100; suffix++ {
		dirname := name
		if suffix > 0 {
			dirname = fmt.Sprintf("%s (%d)", name, suffix)
		}
		dir, err := vfs.NewDirDocWithPath(dirname, consts.RootDirID, "/", nil)
		if err != nil {
			return nil, err
		}
		if exists, err := vfs.Exists(fs, dir.Fullpath); err != nil {
			return nil, err
		} else if exists {
			continue
		}
		if shared, err := folderShared(inst, dir); err != nil {
			return nil, err
		} else if shared {
			root, err := fs.DirByID(consts.RootDirID)
			if err != nil {
				return nil, err
			}
			if shared, err := folderShared(inst, root); err != nil {
				return nil, err
			} else if shared {
				return nil, errUnsafeFolder
			}
			continue
		}
		dir.CozyMetadata = vfs.NewCozyMetadata(inst.PageURL("/", nil))
		if err = fs.CreateDir(dir); errors.Is(err, os.ErrExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		dir, err = fs.DirByID(dir.ID())
		if err != nil {
			return nil, err
		}
		if shared, err := folderShared(inst, dir); err != nil {
			return nil, err
		} else if shared {
			return nil, errUnsafeFolder
		}
		binding.M["directory_id"] = dir.ID()
		if binding.Rev() == "" {
			err = couchdb.CreateNamedDocWithDB(inst, &binding)
		} else {
			err = couchdb.UpdateDoc(inst, &binding)
		}
		if err != nil {
			return nil, err
		}
		return dir, nil
	}
	return nil, os.ErrExist
}

func folderShared(inst *instance.Instance, dir *vfs.DirDoc) (bool, error) {
	// A move may leave stale paths. Never infer privacy from a partial chain.
	target := dir.ID()
	if target == "" { // Before CreateDir the candidate has no ID yet.
		target = dir.DirID
	}
	chain := map[string]*vfs.DirDoc{}
	for {
		if chain[dir.ID()] != nil || dir.ID() == consts.TrashDirID || dir.RestorePath != "" || vfs.IsInTrash(dir.Fullpath) {
			return false, errUnsafeFolder
		}
		chain[dir.ID()] = dir
		if dir.ID() == consts.RootDirID {
			break
		}
		parent, err := inst.VFS().DirByID(dir.DirID)
		if err != nil {
			return false, err
		}
		if dir.Fullpath != path.Join(parent.Fullpath, dir.Name()) {
			return false, errUnsafeFolder
		}
		dir = parent
	}
	roots, err := sharing.LoadOwnedDriveRoots(inst)
	if err != nil {
		return false, err
	}
	drives, err := roots.DriveIDsContaining(target)
	if err != nil {
		return false, err
	}
	if len(drives) > 0 {
		return true, nil
	}
	sharings, err := sharing.GetSharingsByDocType(inst, consts.Files)
	if err != nil {
		return false, err
	}
	for _, s := range sharings {
		if !s.Active {
			continue
		}
		for _, rule := range s.Rules {
			if rule.Local || rule.DocType != consts.Files {
				continue
			}
			for id, d := range chain {
				switch {
				case rule.FilesByID():
					if slices.Contains(rule.Values, id) {
						return true, nil
					}
				case rule.Selector == couchdb.SelectorReferencedBy:
					for _, ref := range d.ReferencedBy {
						if slices.Contains(rule.Values, ref.Type+"/"+ref.ID) {
							return true, nil
						}
					}
				case rule.Selector == "name" || rule.Selector == "type" || rule.Selector == "tags":
					if (permission.Rule{Selector: rule.Selector, Values: rule.Values}).ValuesMatch(d) {
						return true, nil
					}
				default:
					return false, errUnsafeFolder
				}
			}
		}
	}
	return linkedFolder(inst, chain)
}

func linkedFolder(inst *instance.Instance, chain map[string]*vfs.DirDoc) (bool, error) {
	// Read one view snapshot, including wildcard grants and links by reference.
	var res couchdb.ViewResponse
	if err := couchdb.ExecView(inst, couchdb.PermissionsShareByCView, &couchdb.ViewRequest{IncludeDocs: true}, &res); err != nil {
		return false, err
	}
	for _, row := range res.Rows {
		var link permission.Permission
		if err := json.Unmarshal(row.Doc, &link); err != nil {
			return false, err
		}
		if link.Expired() {
			continue
		}
		if err := link.CheckShareSource(inst); err != nil {
			if couchdb.IsNotFoundError(err) && !couchdb.IsNoDatabaseError(err) {
				continue
			}
			return false, err
		}
		for _, rule := range link.Permissions {
			if !permission.MatchType(rule, consts.Files) {
				continue
			}
			if len(rule.Values) == 0 {
				return true, nil
			}
			for id, d := range chain {
				if rule.ValuesMatch(d) || (rule.Selector == "" && id != "" && slices.Contains(rule.Values, id)) {
					return true, nil
				}
			}
		}
	}
	return false, nil
}
