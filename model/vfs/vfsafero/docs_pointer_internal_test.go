package vfsafero

import "github.com/cozy/cozy-stack/model/vfs"

func CreateEmptyDocsPointerForTest(fs vfs.VFS, dir *vfs.DirDoc, bindingRev, name string, pointer vfs.Pointer) (*vfs.FileDoc, error) {
	return fs.(*aferoVFS).createEmptyDocsPointer(dir, bindingRev, name, pointer, docsPointerWriteAssurance{})
}

func CreateEmptyDocsPointerWithAssuranceForTest(fs vfs.VFS, dir *vfs.DirDoc, bindingRev, name string, pointer vfs.Pointer, exclusiveStorage, directCouchDB bool) (*vfs.FileDoc, error) {
	return fs.(*aferoVFS).createEmptyDocsPointer(dir, bindingRev, name, pointer, docsPointerWriteAssurance{
		exclusiveStorage: exclusiveStorage,
		directCouchDB:    directCouchDB,
	})
}
