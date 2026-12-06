package pointer

import (
	"sync"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/couchdb/mango"
)

func init() {
	lifecycle.OnDestroyed = append(lifecycle.OnDestroyed, func(inst *instance.Instance) {
		indexedDBs.Delete(inst.DBPrefix())
	})
}

// ExternalIDKey is the metadata key of the document a pointer stands for.
const ExternalIDKey = "externalId"

// ExternalRoleKey is the metadata key of the role of the owner of the instance
// on the document.
const ExternalRoleKey = "externalRole"

// ExternalAsOfKey is the metadata key of the asOf of the last command applied
// to the pointer.
const ExternalAsOfKey = "externalAsOf"

var externalIDIndex = mango.MakeIndex(consts.Files, "by-external-id", mango.IndexDef{Fields: []string{"metadata.externalId"}})

// findAll returns the files of the instance holding the document, but the
// copies not taken in yet.
func findAll(inst *instance.Instance, externalID string) ([]*vfs.FileDoc, error) {
	if externalID == "" {
		return nil, nil
	}
	// shortcut: a source with more than 100 unhandled copies on one instance may be missed; a mango filter on the mark would lift it
	files, err := findPointers(inst, mango.And(mango.Equal("type", consts.FileType), mango.Equal("metadata.externalId", externalID)), 100)
	if err != nil {
		return nil, err
	}
	handled := files[:0]
	for _, f := range files {
		if !isUnhandledCopy(f) {
			handled = append(handled, f)
		}
	}
	return handled, nil
}

// isUnhandledCopy tells if the file is a copy of a pointer made in Drive that
// the service has not taken in yet.
func isUnhandledCopy(f *vfs.FileDoc) bool {
	_, ok := f.Metadata[vfs.MetadataExternalCopyOf]
	return ok
}

// List returns every pointer of the instance.
func List(inst *instance.Instance) ([]*vfs.FileDoc, error) {
	return findPointers(inst, mango.And(mango.Equal("type", consts.FileType), mango.Exists("metadata.externalId")), 10000)
}

// indexedDBs are the instances whose index by externalId this process has
// declared: declaring it on every lookup saturates CouchDB under load.
var indexedDBs sync.Map

// defineIndex is replaced by the tests.
var defineIndex = couchdb.DefineIndex

func ensureIndex(inst *instance.Instance) error {
	if _, ok := indexedDBs.Load(inst.DBPrefix()); ok {
		return nil
	}
	if err := defineIndex(inst, externalIDIndex); err != nil {
		return err
	}
	indexedDBs.Store(inst.DBPrefix(), struct{}{})
	return nil
}

func findPointers(inst *instance.Instance, selector mango.Filter, limit int) ([]*vfs.FileDoc, error) {
	if err := ensureIndex(inst); err != nil {
		return nil, err
	}
	var files []*vfs.FileDoc
	req := &couchdb.FindRequest{UseIndex: "by-external-id", Selector: selector, Limit: limit}
	err := couchdb.FindDocs(inst, consts.Files, req, &files)
	if couchdb.IsNoIndexError(err) || couchdb.IsNoDatabaseError(err) {
		// Another process destroyed and recreated the instance: its index, or
		// its database of files, is gone. Declaring the index creates both.
		indexedDBs.Delete(inst.DBPrefix())
		if err = ensureIndex(inst); err != nil {
			return nil, err
		}
		files = nil
		err = couchdb.FindDocs(inst, consts.Files, req, &files)
	}
	if err != nil {
		return nil, err
	}
	return files, nil
}
