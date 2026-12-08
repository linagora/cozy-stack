package pointer

import (
	"errors"
	"fmt"
	"os"
	"path"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/metadata"
)

// olderThanApplied tells if asOf is older than the last command applied to
// the pointer. The writes of a person leave externalAsOf as it is.
func olderThanApplied(file *vfs.FileDoc, asOf time.Time) bool {
	applied := appliedAsOf(file)
	return !applied.IsZero() && asOf.Before(applied)
}

// appliedAsOf returns the asOf of the last command applied to the pointer, or
// the zero time.
func appliedAsOf(file *vfs.FileDoc) time.Time {
	raw, _ := file.Metadata[ExternalAsOfKey].(string)
	applied, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}
	}
	return applied
}

// Ensure creates the pointer of a document, or brings the existing one to the
// wanted name, folder and metadata. A pointer in the trash is left there.
func Ensure(inst *instance.Instance, b *Batch, it *Item, file *vfs.FileDoc) (*vfs.FileDoc, error) {
	fs := inst.VFS()
	meta := vfs.Metadata{ExternalIDKey: it.ExternalID, ExternalAsOfKey: it.AsOf.UTC().Format(time.RFC3339Nano)}
	if it.Role != "" {
		meta[ExternalRoleKey] = it.Role
	}
	if file != nil {
		return update(inst, file, b, it, meta)
	}
	dirID := it.DirID
	if dirID == "" {
		dir, err := resolveNamedFolder(fs, b.Folder)
		if err != nil {
			return nil, err
		}
		dirID = dir.ID()
	}
	now := time.Now()
	doc, err := vfs.NewFileDoc(it.Name, dirID, 0, nil, b.Mime, "", now, false, false, false, nil)
	if err != nil {
		return nil, err
	}
	doc.Metadata = meta
	doc.CozyMetadata = vfs.NewCozyMetadata(inst.PageURL("/", nil))
	doc.CozyMetadata.CreatedByApp = b.App
	doc.CozyMetadata.UpdatedByApp(&metadata.UpdatedByAppEntry{Slug: b.App, Date: now, Instance: inst.PageURL("/", nil)})
	if it.DirID != "" {
		doc.MarkCreationProof(it.Proof)
	}
	doc.DocName = uniqueName(fs, dirID, doc.DocName)
	f, err := fs.CreateFile(doc, nil)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	return doc, nil
}

// resolveNamedFolder only accepts the exact direct child of the instance root.
// A CouchDB path match alone does not establish that it is that directory.
func resolveNamedFolder(fs vfs.VFS, name string) (*vfs.DirDoc, error) {
	if !validFolder(name) {
		return nil, vfs.ErrIllegalFilename
	}
	pathname := "/" + name
	dir, err := fs.DirByPath(pathname)
	if errors.Is(err, os.ErrNotExist) {
		dir, err = vfs.NewDirDocWithPath(name, consts.RootDirID, "/", nil)
		if err != nil {
			return nil, err
		}
		dir.CozyMetadata = vfs.NewCozyMetadata("")
		err = fs.CreateDir(dir)
		if errors.Is(err, os.ErrExist) {
			dir, err = fs.DirByPath(pathname)
		}
	}
	if err != nil {
		return nil, err
	}
	if dir == nil || dir.Type != consts.DirType || dir.DirID != consts.RootDirID || dir.Fullpath != pathname || dir.DocName != name {
		return nil, fmt.Errorf("%w: named folder does not match the resolved directory", errDefinitive)
	}
	switch dir.ID() {
	case "", consts.RootDirID, consts.TrashDirID, consts.SharedWithMeDirID, consts.NoLongerSharedDirID, consts.SharedDrivesDirID:
		return nil, fmt.Errorf("%w: named folder is not an eligible destination", errDefinitive)
	}
	return dir, nil
}

func update(inst *instance.Instance, file *vfs.FileDoc, b *Batch, it *Item, meta vfs.Metadata) (*vfs.FileDoc, error) {
	fs := inst.VFS()
	patch := &vfs.DocPatch{}
	merged := vfs.Metadata{}
	for k, v := range file.Metadata {
		merged[k] = v
	}
	for k, v := range meta {
		merged[k] = v
	}
	if it.Role == "" {
		delete(merged, ExternalRoleKey)
	}
	// The service took the copy in: it points to its own document now
	delete(merged, vfs.MetadataExternalCopyOf)
	// The asOf is written even when nothing else changes: an older command
	// arriving later must find it
	patch.Metadata = &merged
	// A new extension would give the file another mime, and take it out of the
	// pointers of the batch
	patch.Mime = &b.Mime
	moves := !file.Trashed && it.DirID != "" && file.DirID != it.DirID
	if moves {
		dirID := it.DirID
		patch.DirID = &dirID
	}
	if !file.Trashed && (file.DocName != it.Name || moves) {
		// The name is taken in the folder the file ends in
		target := file.DirID
		if moves {
			target = it.DirID
		}
		name := uniqueName(fs, target, it.Name)
		if name != file.DocName {
			patch.Name = &name
		}
	}
	now := time.Now()
	patch.UpdatedAt = &now
	markWrite(inst, file, b.App, it.AsOf)
	return vfs.ModifyFileMetadata(fs, file, patch)
}

// maxSuffix is the last number uniqueName writes: the suffixes of the stack are
// " (2)" to " (99)", and only those (see takenSuffix).
const maxSuffix = 99

// uniqueName suffixes the name when a file or a folder of the folder has it, as
// Drive does: "A (2).docs-note".
func uniqueName(fs vfs.VFS, dirID, name string) string {
	ext := path.Ext(name)
	base := name[:len(name)-len(ext)]
	candidate := name
	for i := 2; i <= maxSuffix; i++ {
		exists, err := fs.GetIndexer().DirChildExists(dirID, candidate)
		if err != nil || !exists {
			return candidate
		}
		candidate = fmt.Sprintf("%s (%d)%s", base, i, ext)
	}
	return candidate
}

// markWrite names the service in the file, so the consumers of the file events
// tell its writes from the ones of a person.
func markWrite(inst *instance.Instance, file *vfs.FileDoc, app string, asOf time.Time) {
	if file.CozyMetadata == nil {
		file.CozyMetadata = vfs.NewCozyMetadata(inst.PageURL("/", nil))
	}
	file.CozyMetadata.UpdatedByApp(&metadata.UpdatedByAppEntry{Slug: app, Date: time.Now(), Instance: inst.PageURL("/", nil)})
	if file.Metadata == nil {
		file.Metadata = vfs.Metadata{}
	}
	file.Metadata[ExternalAsOfKey] = asOf.UTC().Format(time.RFC3339Nano)
}
