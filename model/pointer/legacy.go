package pointer

import (
	"errors"
	"slices"
	"time"

	"github.com/cozy/cozy-stack/model/app"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/couchdb/mango"
)

// AdoptLegacyPointers gives the server-owned identity to the pointers written
// before it existed: the files of the mime type that a side service created
// with its app name and only a metadata.externalId. A copy waiting for its
// own document and a file that has an identity already are left. It returns
// the IDs of the files adopted, or that it would adopt on a dry run.
func AdoptLegacyPointers(inst *instance.Instance, mime, app string, dryRun bool) ([]string, error) {
	if mime == "" || app == "" {
		return nil, errors.New("adopting pointers requires a mime type and the app of their writer")
	}
	mu := config.Lock().LongOperation(inst, "pointers")
	if err := mu.Lock(); err != nil {
		return nil, err
	}
	defer mu.Unlock()

	var adopted []string
	for after := ""; ; {
		var page []*vfs.FileDoc
		req := &couchdb.FindRequest{
			UseIndex: couchdb.LegacyPointerFilesIndex.Request.DDoc,
			Selector: mango.And(
				mango.Gt("metadata.externalId", after),
				mango.Equal("type", consts.FileType),
				mango.Equal("mime", mime),
			),
			Sort: mango.SortBy{
				{Field: "metadata.externalId", Direction: mango.Asc},
				{Field: "_id", Direction: mango.Asc},
			},
			Limit: lookupPageSize,
		}
		err := couchdb.FindDocs(inst, consts.Files, req, &page)
		if couchdb.IsNoUsableIndexError(err) {
			if err = couchdb.DefineIndex(inst, couchdb.LegacyPointerFilesIndex); err == nil {
				err = couchdb.FindDocs(inst, consts.Files, req, &page)
			}
		}
		if err != nil {
			return adopted, err
		}
		if len(page) == 0 {
			return adopted, nil
		}
		// The last document of the page may go on in the next one: it is read whole.
		last, _ := page[len(page)-1].Metadata["externalId"].(string)
		files := slices.DeleteFunc(page, func(f *vfs.FileDoc) bool { return f.Metadata["externalId"] == last })
		r := &ScopeResolver{inst: inst}
		for next := ""; ; {
			rest, err := r.documentPage(mime, last, next, legacyDocumentLookup)
			if err != nil {
				return adopted, err
			}
			files = append(files, rest...)
			if len(rest) < lookupPageSize {
				break
			}
			next = rest[len(rest)-1].ID()
		}
		for _, file := range files {
			identity, ok := legacyIdentity(file, mime, app)
			if !ok {
				continue
			}
			if !dryRun {
				file.Pointer = &identity
				if err := couchdb.UpdateDoc(inst, file); err != nil {
					return adopted, err
				}
			}
			adopted = append(adopted, file.ID())
		}
		if len(page) < lookupPageSize {
			return adopted, nil
		}
		after = last
	}
}

// legacyIdentity is the identity a legacy pointer carries in its metadata.
func legacyIdentity(file *vfs.FileDoc, mime, app string) (vfs.Pointer, bool) {
	id, _ := file.Metadata["externalId"].(string)
	_, copyPending := file.Metadata["externalCopyOf"]
	if file.Type != consts.FileType || file.Mime != mime || file.Pointer != nil || id == "" || copyPending ||
		file.CozyMetadata == nil || file.CozyMetadata.CreatedByApp != app {
		return vfs.Pointer{}, false
	}
	identity := vfs.Pointer{ExternalID: id}
	identity.Role, _ = file.Metadata["externalRole"].(string)
	if raw, ok := file.Metadata["externalAsOf"].(string); ok {
		identity.AsOf, _ = time.Parse(time.RFC3339Nano, raw)
	}
	return identity, true
}

// BindLegacyFolder binds the folder where the legacy pointers of the app are,
// at the root and named after its magic_folder, as the folder of its new
// pointers, when the app has none yet. Otherwise the new pointers would go to
// another folder next to it. It returns the folder bound, or that it would
// bind on a dry run, or nil.
func BindLegacyFolder(inst *instance.Instance, slug string, pointerIDs []string, dryRun bool) (*vfs.DirDoc, error) {
	// The lock of EnsureFolder: the binding is written by one of them only.
	mu := config.Lock().LongOperation(inst, "pointer-folder-"+slug)
	if err := mu.Lock(); err != nil {
		return nil, err
	}
	defer mu.Unlock()
	manifest, err := app.GetWebappBySlug(inst, slug)
	if err != nil {
		return nil, err
	}
	var binding couchdb.JSONDoc
	err = couchdb.GetDoc(inst, consts.PointerFolders, slug, &binding)
	if err == nil {
		return nil, nil
	}
	if !couchdb.IsNotFoundError(err) {
		return nil, err
	}
	names := []string{manifest.MagicFolderName(""), manifest.MagicFolderName(inst.Locale)}
	for _, id := range pointerIDs {
		var file vfs.FileDoc
		if err := couchdb.GetDoc(inst, consts.Files, id, &file); err != nil {
			return nil, err
		}
		dir, err := privateFolder(inst, file.DirID)
		if err != nil {
			return nil, err
		}
		if dir == nil || dir.DirID != consts.RootDirID || !slices.Contains(names, dir.DocName) || !validFolder(dir.DocName) {
			continue
		}
		if dryRun {
			return dir, nil
		}
		doc := couchdb.JSONDoc{Type: consts.PointerFolders, M: map[string]interface{}{"_id": slug, "directory_id": dir.ID()}}
		return dir, couchdb.CreateNamedDocWithDB(inst, &doc)
	}
	return nil, nil
}
