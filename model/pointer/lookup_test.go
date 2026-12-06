package pointer

import (
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
)

// FindByExternalID returns the pointer of a document on the instance, or nil.
// A pointer in the trash counts: it is the same file. A copy made in Drive
// that the service has not taken in yet is not: it keeps the externalId of
// its source.
func FindByExternalID(inst *instance.Instance, externalID string) (*vfs.FileDoc, error) {
	files, err := findAll(inst, externalID)
	if err != nil || len(files) == 0 {
		return nil, err
	}
	return files[0], nil
}
