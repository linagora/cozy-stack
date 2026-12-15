package pointer

import (
	"errors"
	"fmt"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/couchdb/mango"
)

const lookupPageSize = 100

// FindByFileID returns the named live candidate and its current scope, not
// authorization to change it. A missing or ineligible file returns nil and
// an empty scope. This does not prove removal: the file may be in the trash.
// Never substitute another file of the same document.
func (r *ScopeResolver) FindByFileID(mime, docExternalID, fileID string) (*vfs.FileDoc, string, error) {
	if mime == "" || docExternalID == "" || fileID == "" {
		return nil, "", errors.New("pointer lookup requires a MIME type, document ID and file ID")
	}
	// VFS.FileByID also reports a missing database as a missing file.
	file := &vfs.FileDoc{}
	err := couchdb.GetDoc(r.inst, consts.Files, fileID, file)
	if couchdb.IsNotFoundError(err) && !couchdb.IsNoDatabaseError(err) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	if file.Type != consts.FileType || !matchesDocument(file, mime, docExternalID) {
		return nil, "", nil
	}
	scope, ok, err := r.FileScope(file)
	if err != nil || !ok {
		return nil, "", err
	}
	return file, scope, nil
}

func matchesDocument(file *vfs.FileDoc, mime, docExternalID string) bool {
	_, copyPending := file.Metadata["externalCopyOf"]
	return !copyPending && file.Metadata["externalId"] == docExternalID && file.Mime == mime
}

// FindByExternalID returns all live candidates for a document in an explicit
// scope. ScopeDrive can include several drives. A metadata match is neither
// proof of origin nor permission to write. An empty result says nothing about
// the trash or about copies still waiting for their own document ID.
func (r *ScopeResolver) FindByExternalID(mime, docExternalID, scope string) ([]*vfs.FileDoc, error) {
	if mime == "" || docExternalID == "" || (scope != ScopePersonal && scope != ScopeDrive) {
		return nil, errors.New("pointer lookup requires a MIME type, document ID and explicit scope")
	}
	var matches []*vfs.FileDoc
	for after := ""; ; {
		files, err := r.documentPage(mime, docExternalID, after)
		if err != nil {
			return nil, err
		}
		for _, file := range files {
			// CouchDB string collation need not imply byte equality.
			if !matchesDocument(file, mime, docExternalID) {
				continue
			}
			placement, ok, err := r.FileScope(file)
			if err != nil {
				return nil, fmt.Errorf("pointer file %q: %w", file.ID(), err)
			}
			if ok && placement == scope {
				matches = append(matches, file)
			}
		}
		if len(files) < lookupPageSize {
			return matches, nil
		}
		after = files[len(files)-1].ID()
	}
}

// A Mango bookmark can skip the next file if the last row was deleted.
// Page by file ID within the document instead.
func (r *ScopeResolver) documentPage(mime, docExternalID, after string) ([]*vfs.FileDoc, error) {
	index := couchdb.PointerFilesIndex
	req := &couchdb.FindRequest{
		UseIndex: index.Request.DDoc,
		Selector: mango.And(
			mango.Equal("metadata.externalId", docExternalID),
			mango.Gt("_id", after),
			mango.Equal("type", consts.FileType),
			mango.Equal("mime", mime),
		),
		Sort: mango.SortBy{
			{Field: "metadata.externalId", Direction: mango.Asc},
			{Field: "_id", Direction: mango.Asc},
		},
		Limit: lookupPageSize,
	}
	var files []*vfs.FileDoc
	err := couchdb.FindDocs(r.inst, consts.Files, req, &files)
	if couchdb.IsNoUsableIndexError(err) {
		if err := couchdb.DefineIndex(r.inst, index); err != nil {
			return nil, err
		}
		err = couchdb.FindDocs(r.inst, consts.Files, req, &files)
		// CouchDB can acknowledge creation before Mango sees the index.
		if couchdb.IsNoUsableIndexError(err) {
			time.Sleep(100 * time.Millisecond)
			err = couchdb.FindDocs(r.inst, consts.Files, req, &files)
		}
	}
	return files, err
}
