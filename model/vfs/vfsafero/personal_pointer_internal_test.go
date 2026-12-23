package vfsafero

import "github.com/cozy/cozy-stack/model/vfs"

func CreateEmptyPersonalPointerForTest(fs vfs.VFS, instanceURL, appSlug, mediaType string, dir *vfs.DirDoc, bindingRev, name string, pointer vfs.Pointer, exclusiveStorage, directCouchDB bool) (*vfs.FileDoc, error) {
	return fs.(*aferoVFS).createEmptyPersonalPointer(instanceURL, appSlug, mediaType, pointerFolderSnapshot{
		bindingRev: bindingRev,
		dirID:      dir.ID(),
		dirRev:     dir.Rev(),
	}, name, pointer, pointerWriteAssurance{
		exclusiveStorage: exclusiveStorage,
		directCouchDB:    directCouchDB,
	}, func() error { return nil })
}
