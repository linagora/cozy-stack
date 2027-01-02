package pointer

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/cozy/cozy-stack/model/app"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	build "github.com/cozy/cozy-stack/pkg/config"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

var errUnsafeFolder = errors.New("cannot establish a private pointer folder")

// EnsureFolder returns a candidate for a new personal pointer of the webapp
// slug without an explicit destination, in the folder its manifest declares.
// Each app has its own folder. This snapshot is not authorization to write:
// a writer that does not check the binding and exposure again accepts that the
// folder may change before its write.
func EnsureFolder(inst *instance.Instance, slug string) (*vfs.DirDoc, error) {
	mu := config.Lock().LongOperation(inst, "pointer-folder-"+slug)
	if err := mu.Lock(); err != nil {
		return nil, err
	}
	defer mu.Unlock()

	manifest, err := app.GetWebappBySlug(inst, slug)
	if err != nil {
		return nil, err
	}
	if manifest.State() != app.Ready {
		return nil, app.ErrBadState
	}

	binding := couchdb.JSONDoc{M: map[string]interface{}{"_id": slug}}
	err = couchdb.GetDoc(inst, consts.PointerFolders, binding.ID(), &binding)
	binding.Type = consts.PointerFolders
	if err != nil && (!couchdb.IsNotFoundError(err) || couchdb.IsDeletedError(err)) {
		return nil, err
	}
	if id, ok := binding.M["directory_id"].(string); err == nil && (!ok || id == consts.RootDirID || id == consts.TrashDirID) {
		return nil, errUnsafeFolder
	} else if id != "" {
		dir, err := privateFolder(inst, id)
		if err == nil && dir != nil && !slices.Contains(dir.ReferencedBy, appReference(slug)) {
			// A folder bound before the reference was added gets it, unless
			// the reference itself would expose it: it is checked before it
			// is saved, and the folder stays bound without it.
			updated := dir.Clone().(*vfs.DirDoc)
			updated.AddReferencedBy(appReference(slug))
			var exposed map[*vfs.DirDoc]bool
			if exposed, err = exposedFolders(inst, []*vfs.DirDoc{updated}, false); err == nil && !exposed[updated] {
				if err = inst.VFS().UpdateDirDoc(dir, updated); err == nil {
					dir, err = privateFolder(inst, id)
				}
			}
		}
		if err != nil || dir != nil {
			return dir, err
		}
		// Detach even if the replacement cannot be created.
		binding.M["directory_id"] = ""
		if err := couchdb.UpdateDoc(inst, &binding); err != nil {
			return nil, err
		}
	}

	name := manifest.MagicFolderName(inst.Locale)
	if !validFolder(manifest.MagicFolderName("")) || !validFolder(name) {
		return nil, errUnsafeFolder
	}
	fs := inst.VFS()
	root, err := fs.DirByID(consts.RootDirID)
	if err != nil {
		return nil, err
	} else if !validRoot(root) {
		return nil, errUnsafeFolder
	}
	// Use one exposure snapshot for the root and all possible names.
	candidates := []*vfs.DirDoc{root}
	for suffix := range 100 {
		dirname := name
		if suffix > 0 {
			dirname = fmt.Sprintf("%s (%d)", name, suffix)
		}
		dir, err := vfs.NewDirDocWithParent(dirname, root, nil)
		if err != nil {
			return nil, err
		}
		// For Drive to show the folder of the app; the binding alone places
		// the pointers, the stack never reads this reference. Checked with
		// the folder: a rule may match it.
		dir.AddReferencedBy(appReference(slug))
		candidates = append(candidates, dir)
	}
	exposed, err := exposedFolders(inst, candidates, false)
	if err != nil {
		return nil, err
	} else if exposed[root] {
		return nil, errUnsafeFolder
	}
	skipped := false
	for _, dir := range candidates[1:] {
		if exposed[dir] {
			skipped = true
			continue
		}
		// Unlike vfs.MagicDirs, never adopt a directory.
		if exists, err := fs.DirChildExists(dir.DirID, dir.Name()); err != nil {
			return nil, err
		} else if exists {
			continue
		}
		dir.CozyMetadata = vfs.NewCozyMetadata(inst.PageURL("/", nil))
		if err = fs.CreateDir(dir); errors.Is(err, os.ErrExist) {
			continue
		} else if err == nil {
			dir, err = privateFolder(inst, dir.ID())
		}
		if err != nil {
			return nil, err
		} else if dir == nil {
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
	if skipped {
		// Some names were free but exposed, by a rule on them or on the
		// reference of the app: the cause is the exposure.
		return nil, errUnsafeFolder
	}
	return nil, os.ErrExist
}

func validRoot(dir *vfs.DirDoc) bool {
	return dir.ID() == consts.RootDirID && dir.Fullpath == "/" && dir.DirID == "" && dir.RestorePath == ""
}

// privateFolder returns nil without error only for a missing, trashed or exposed
// folder, or one in a reserved sharing subtree.
func privateFolder(inst *instance.Instance, id string) (*vfs.DirDoc, error) {
	return checkFolder(inst, id, false)
}

// linkedFolder is privateFolder, where a public link on the folder or on one
// of its ancestors does not count as an exposure.
func linkedFolder(inst *instance.Instance, id string) (*vfs.DirDoc, error) {
	return checkFolder(inst, id, true)
}

func checkFolder(inst *instance.Instance, id string, allowLinks bool) (*vfs.DirDoc, error) {
	var chain []*vfs.DirDoc
	seen := map[string]bool{}
	for {
		var dir vfs.DirDoc
		// DirByID also maps a missing database or a wrong document type to os.ErrNotExist.
		err := couchdb.GetDoc(inst, consts.Files, id, &dir)
		if err != nil {
			if len(chain) == 0 && couchdb.IsNotFoundError(err) && !couchdb.IsNoDatabaseError(err) {
				return nil, nil
			}
			return nil, err
		}
		if seen[id] || dir.ID() != id || dir.Type != consts.DirType || (dir.RestorePath != "" && !vfs.IsInTrash(dir.Fullpath)) ||
			(id == consts.TrashDirID && (dir.DirID != consts.RootDirID || dir.Fullpath != vfs.TrashDirName)) {
			return nil, errUnsafeFolder
		}
		if len(chain) > 0 {
			child := chain[len(chain)-1]
			if vfs.CheckFileName(child.Name()) != nil || child.Fullpath != path.Join(dir.Fullpath, child.Name()) {
				return nil, errUnsafeFolder
			}
		}
		chain = append(chain, &dir)
		seen[id] = true
		if id == consts.RootDirID {
			if !validRoot(&dir) || seen[consts.TrashDirID] != vfs.IsInTrash(chain[0].Fullpath) {
				return nil, errUnsafeFolder
			}
			break
		}
		id = dir.DirID
	}
	if seen[consts.TrashDirID] || seen[consts.SharedWithMeDirID] || seen[consts.NoLongerSharedDirID] {
		return nil, nil
	}
	exposed, err := exposedFolders(inst, chain, allowLinks)
	if err != nil || len(exposed) != 0 {
		return nil, err
	}
	return chain[0], nil
}

// exposedFolders tells which folders a drive, a sharing or a code exposes.
// With allowLinks, a public link is no exposure; the preview and interact
// codes of a sharing are.
func exposedFolders(inst *instance.Instance, dirs []*vfs.DirDoc, allowLinks bool) (map[*vfs.DirDoc]bool, error) {
	roots, err := sharing.LoadOwnedDriveRoots(inst)
	if err != nil {
		return nil, err
	}
	for _, d := range dirs {
		if roots.IsDirectoryDriveRoot(d.ID()) {
			return map[*vfs.DirDoc]bool{d: true}, nil
		}
	}
	sharings, err := sharing.GetSharingsByDocType(inst, consts.Files)
	if err != nil {
		return nil, err
	}
	exposed := map[*vfs.DirDoc]bool{}
	for _, s := range sharings {
		if !s.Active {
			continue
		}
		for _, rule := range s.Rules {
			if rule.Local || rule.DocType != consts.Files {
				continue
			}
			for _, d := range dirs {
				var match bool
				switch {
				case rule.FilesByID():
					match = d.ID() != "" && slices.Contains(rule.Values, d.ID())
				case rule.Selector == couchdb.SelectorReferencedBy:
					match = slices.ContainsFunc(d.ReferencedBy, func(ref couchdb.DocReference) bool {
						return slices.Contains(rule.Values, ref.Type+"/"+ref.ID)
					})
				case rule.Selector == "name" || rule.Selector == "type" || rule.Selector == "tags":
					match = (permission.Rule{Selector: rule.Selector, Values: rule.Values}).ValuesMatch(d)
				default:
					return nil, errUnsafeFolder
				}
				if match {
					exposed[d] = true
				}
			}
		}
	}
	var res couchdb.ViewResponse
	if err := couchdb.ExecView(inst, couchdb.PermissionsShareByCView, &couchdb.ViewRequest{IncludeDocs: true}, &res); err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	pending := map[string][]*vfs.DirDoc{}
	for _, row := range res.Rows {
		if seen[row.ID] {
			continue
		}
		seen[row.ID] = true
		var link permission.Permission
		if err := json.Unmarshal(row.Doc, &link); err != nil {
			return nil, err
		}
		if link.Expired() || (allowLinks && link.Type == permission.TypeShareByLink && !strings.HasPrefix(link.SourceID, consts.Sharings+"/")) {
			continue
		}
		for _, d := range dirs {
			if exposed[d] || !slices.ContainsFunc(link.Permissions, func(rule permission.Rule) bool {
				return permission.MatchType(rule, consts.Files) && (len(rule.Values) == 0 || rule.ValuesMatch(d) ||
					(rule.Selector == "" && d.ID() != "" && slices.Contains(rule.Values, d.ID())))
			}) {
				continue
			}
			// Apps and konnectors can return under the same ID after reinstall.
			if id, ok := strings.CutPrefix(link.SourceID, consts.Sharings+"/"); ok && id != "" && !strings.HasPrefix(id, "_") && !build.IsDevRelease() && sharings[id] == nil {
				pending[id] = append(pending[id], d)
			} else {
				exposed[d] = true
			}
		}
	}
	for id, matches := range pending {
		if err := couchdb.GetDoc(inst, consts.Sharings, id, &sharing.Sharing{}); err != nil {
			if couchdb.IsNotFoundError(err) && !couchdb.IsNoDatabaseError(err) {
				continue
			}
			return nil, err
		}
		for _, d := range matches {
			exposed[d] = true
		}
	}
	return exposed, nil
}

// appReference is the reference Drive reads to show the folder of an app.
func appReference(slug string) couchdb.DocReference {
	return couchdb.DocReference{Type: consts.Apps, ID: consts.Apps + "/" + slug}
}
