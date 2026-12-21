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

type documentLookup struct {
	field   string
	index   *mango.Index
	matches func(*vfs.FileDoc, string, string) bool
}

var (
	legacyDocumentLookup  = documentLookup{"metadata.externalId", couchdb.LegacyPointerFilesIndex, matchesDocument}
	trustedDocumentLookup = documentLookup{"pointer.externalId", couchdb.TrustedPointerFilesIndex, matchesTrustedDocument}
)

// FindByItem returns live candidates and their lookup scope for a checked
// item on this instance. An exact file reports its current scope, or no scope
// on a miss. Neither the scope nor a match authorizes a write. In particular,
// drive candidates may belong to different drives. A fileId bypasses other
// hints: writers must check the actual scope against Scope and MemberHost.
func (r *ScopeResolver) FindByItem(mime string, item *BatchItem) ([]*vfs.FileDoc, string, error) {
	switch item.Op {
	case OpEnsure, OpRemove, OpTrash, OpRestore:
	default:
		return nil, "", errors.New("pointer lookup requires a single-document operation")
	}
	if item.FileID != "" {
		file, scope, err := r.FindByFileID(mime, item.DocExternalID, item.FileID)
		if err != nil || file == nil {
			return nil, "", err
		}
		return []*vfs.FileDoc{file}, scope, nil
	}

	scope, err := r.lookupScope(item)
	if err != nil {
		return nil, "", err
	}
	files, err := r.FindByExternalID(mime, item.DocExternalID, scope)
	if err != nil {
		return nil, "", err
	}
	return files, scope, nil
}

func (r *ScopeResolver) lookupScope(item *BatchItem) (string, error) {
	switch {
	case item.Scope != "":
		return item.Scope, nil
	case item.MemberHost != "":
		return ScopeDrive, nil
	case item.Op != OpEnsure || item.DirID == "":
		return ScopePersonal, nil
	}
	// A missing, trashed or reserved destination is not evidence of personal placement.
	scope, err := r.dirScope(item.DirID)
	if err != nil {
		return "", fmt.Errorf("pointer destination %q: %w", item.DirID, err)
	}
	return scope, nil
}

// FindByFileID returns the named live candidate and its current scope, not
// authorization to change it. A missing or ineligible file returns nil and
// an empty scope. This does not prove removal: the file may be in the trash.
// Never substitute another file of the same document.
func (r *ScopeResolver) FindByFileID(mime, docExternalID, fileID string) (*vfs.FileDoc, string, error) {
	return r.findByFileID(mime, docExternalID, fileID, matchesDocument)
}

// FindTrustedByFileID only accepts the server-owned identity of the named
// live file. A miss cannot authorize creation or substitution. In particular,
// a legacy metadata match, a copy awaiting its own identity and a trashed file
// are not update targets. The returned scope is not write authorization.
func (r *ScopeResolver) FindTrustedByFileID(mime, docExternalID, fileID string) (*vfs.FileDoc, string, error) {
	return r.findByFileID(mime, docExternalID, fileID, matchesTrustedDocument)
}

func (r *ScopeResolver) findByFileID(mime, docExternalID, fileID string, matches func(*vfs.FileDoc, string, string) bool) (*vfs.FileDoc, string, error) {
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
	if file.Type != consts.FileType || !matches(file, mime, docExternalID) {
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

func matchesTrustedDocument(file *vfs.FileDoc, mime, docExternalID string) bool {
	return file.Type == consts.FileType && file.Mime == mime && file.Pointer != nil &&
		file.Pointer.CopyOf == "" && file.Pointer.ExternalID == docExternalID
}

// FindByExternalID returns all live candidates for a document in an explicit
// scope. ScopeDrive can include several drives. A metadata match is neither
// proof of origin nor permission to write. An empty result says nothing about
// the trash or about copies still waiting for their own document ID.
func (r *ScopeResolver) FindByExternalID(mime, docExternalID, scope string) ([]*vfs.FileDoc, error) {
	return r.findByExternalID(mime, docExternalID, scope, legacyDocumentLookup)
}

// FindTrustedByExternalID returns all live candidates with the server-owned
// document identity in the given scope, excluding pending copies. ScopeDrive
// can include several owned drives. This lookup neither selects among matches
// nor establishes permission to update or create a file.
func (r *ScopeResolver) FindTrustedByExternalID(mime, docExternalID, scope string) ([]*vfs.FileDoc, error) {
	return r.findByExternalID(mime, docExternalID, scope, trustedDocumentLookup)
}

func (r *ScopeResolver) findByExternalID(mime, docExternalID, scope string, lookup documentLookup) ([]*vfs.FileDoc, error) {
	if mime == "" || docExternalID == "" || (scope != ScopePersonal && scope != ScopeDrive) {
		return nil, errors.New("pointer lookup requires a MIME type, document ID and explicit scope")
	}
	var matches []*vfs.FileDoc
	for after := ""; ; {
		files, err := r.documentPage(mime, docExternalID, after, lookup)
		if err != nil {
			return nil, err
		}
		for _, file := range files {
			// CouchDB string collation need not imply byte equality.
			if !lookup.matches(file, mime, docExternalID) {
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
func (r *ScopeResolver) documentPage(mime, docExternalID, after string, lookup documentLookup) ([]*vfs.FileDoc, error) {
	req := &couchdb.FindRequest{
		UseIndex: lookup.index.Request.DDoc,
		Selector: mango.And(
			mango.Equal(lookup.field, docExternalID),
			mango.Gt("_id", after),
			mango.Equal("type", consts.FileType),
			mango.Equal("mime", mime),
		),
		Sort: mango.SortBy{
			{Field: lookup.field, Direction: mango.Asc},
			{Field: "_id", Direction: mango.Asc},
		},
		Limit: lookupPageSize,
	}
	var files []*vfs.FileDoc
	err := couchdb.FindDocs(r.inst, consts.Files, req, &files)
	if couchdb.IsNoUsableIndexError(err) {
		if err := couchdb.DefineIndex(r.inst, lookup.index); err != nil {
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
