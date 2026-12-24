package pointer

import (
	"errors"
	"os"
	"slices"
	"time"

	"github.com/cozy/cozy-stack/model/app"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

// ErrLegacyFolderBoundElsewhere refuses an adoption whose app already has
// another folder for its pointers.
var ErrLegacyFolderBoundElsewhere = errors.New("the pointers of the app are bound to another folder")

// LegacyAdoption is what the adoption of the legacy pointers did, or would do
// on a dry run. The folder, when there is one, is (or would be) the folder of
// the new pointers of the app.
type LegacyAdoption struct {
	// Folder is the folder of the legacy pointers of the app, if any.
	Folder *vfs.DirDoc
	// Adopted are the IDs of the files given their identity.
	Adopted []string
}

// AdoptLegacyPointers gives the server-owned identity to the pointers written
// before it existed, in the folder where they were written: the one at the
// root named after the magic_folder of the app, as the stack made it for the
// side service. Only the files of the mime type in that folder that the side
// service created with only a metadata.externalId are adopted; a copy
// waiting for its own document, a file with an identity, and any file
// elsewhere (moved, or received in a sharing) are left. The folder, private,
// is then bound as the folder of the new pointers of the app, when the app
// has none yet. A second run finds the same folder: it binds it if the first
// one stopped before. An apply adopts only the files approved, by their IDs,
// from the list of a dry run; a folder of the app bound elsewhere refuses the
// run before any write.
func AdoptLegacyPointers(inst *instance.Instance, mime, writer, slug string, approved []string, dryRun bool) (*LegacyAdoption, error) {
	if mime == "" || writer == "" || slug == "" {
		return nil, errors.New("adopting pointers requires a mime type, the app of their writer and the slug of their app")
	}
	mu := config.Lock().LongOperation(inst, "pointers")
	if err := mu.Lock(); err != nil {
		return nil, err
	}
	defer mu.Unlock()
	// The lock of EnsureFolder: the binding is written by one of them only.
	folderMu := config.Lock().LongOperation(inst, "pointer-folder-"+slug)
	if err := folderMu.Lock(); err != nil {
		return nil, err
	}
	defer folderMu.Unlock()

	manifest, err := app.GetWebappBySlug(inst, slug)
	if err != nil {
		return nil, err
	}
	res := &LegacyAdoption{}
	for _, name := range []string{manifest.MagicFolderName(""), manifest.MagicFolderName(inst.Locale)} {
		if !validFolder(name) {
			continue
		}
		dir, err := inst.VFS().DirByPath("/" + name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if res.Folder, err = privateFolder(inst, dir.ID()); err != nil {
			return nil, err
		} else if res.Folder != nil {
			break
		}
	}
	if res.Folder == nil {
		return res, nil
	}

	binding := couchdb.JSONDoc{Type: consts.PointerFolders, M: map[string]interface{}{}}
	err = couchdb.GetDoc(inst, consts.PointerFolders, slug, &binding)
	if err != nil && !couchdb.IsNotFoundError(err) {
		return res, err
	}
	// A binding left without a folder, as EnsureFolder detaches one, is none.
	boundTo, _ := binding.M["directory_id"].(string)
	if boundTo != "" && boundTo != res.Folder.ID() {
		return res, ErrLegacyFolderBoundElsewhere
	}

	iter := inst.VFS().DirIterator(res.Folder, &vfs.IteratorOptions{ByFetch: lookupPageSize})
	for {
		_, file, err := iter.Next()
		if errors.Is(err, vfs.ErrIteratorDone) {
			break
		}
		if err != nil {
			return res, err
		}
		if file == nil {
			continue
		}
		identity, ok := legacyIdentity(file, mime, writer)
		if !ok {
			continue
		}
		// A file shared by its ID gets its metadata from the other members:
		// its externalId is not the one the side service wrote.
		if shared, err := sharedFile(inst, file.ID()); err != nil {
			return res, err
		} else if shared {
			continue
		}
		if !dryRun {
			if !slices.Contains(approved, file.ID()) {
				continue
			}
			file.Pointer = &identity
			if err := couchdb.UpdateDoc(inst, file); err != nil {
				return res, err
			}
		}
		res.Adopted = append(res.Adopted, file.ID())
	}

	if boundTo != "" || dryRun {
		return res, nil
	}
	binding.Type = consts.PointerFolders
	binding.M["directory_id"] = res.Folder.ID()
	if binding.Rev() != "" {
		return res, couchdb.UpdateDoc(inst, &binding)
	}
	binding.M["_id"] = slug
	return res, couchdb.CreateNamedDocWithDB(inst, &binding)
}

// sharedFile tells if a file is shared by its own ID.
func sharedFile(inst *instance.Instance, id string) (bool, error) {
	var doc couchdb.JSONDoc
	err := couchdb.GetDoc(inst, consts.Shared, consts.Files+"/"+id, &doc)
	if couchdb.IsNotFoundError(err) {
		return false, nil
	}
	return err == nil, err
}

// legacyIdentity is the identity a legacy pointer carries in its metadata.
func legacyIdentity(file *vfs.FileDoc, mime, writer string) (vfs.Pointer, bool) {
	id, _ := file.Metadata["externalId"].(string)
	_, copyPending := file.Metadata["externalCopyOf"]
	if file.Type != consts.FileType || file.Mime != mime || file.Pointer != nil || id == "" || copyPending ||
		file.CozyMetadata == nil || file.CozyMetadata.CreatedByApp != writer {
		return vfs.Pointer{}, false
	}
	identity := vfs.Pointer{ExternalID: id}
	identity.Role, _ = file.Metadata["externalRole"].(string)
	if raw, ok := file.Metadata["externalAsOf"].(string); ok {
		identity.AsOf, _ = time.Parse(time.RFC3339Nano, raw)
	}
	return identity, true
}
