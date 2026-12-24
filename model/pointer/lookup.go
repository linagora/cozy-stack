package pointer

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/couchdb/mango"
	"github.com/cozy/cozy-stack/pkg/prefixer"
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
	return file.Mime == mime && file.Pointer != nil &&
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
			if file.Type != consts.FileType || !lookup.matches(file, mime, docExternalID) {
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

// HasPersonalPointer tells if the instance holds a pointer with the
// server-owned identity of the document that may be the personal one: in the
// personal space, wherever the person moved it, in the trash when it comes
// from there, or anywhere its place is unknown. Only when there is none may a
// new personal pointer be created.
func (r *ScopeResolver) HasPersonalPointer(mime, docExternalID string) (bool, error) {
	for after := ""; ; {
		files, err := r.documentPage(mime, docExternalID, after, trustedDocumentLookup)
		if err != nil {
			return false, err
		}
		for _, file := range files {
			if file.Type != consts.FileType || !matchesTrustedDocument(file, mime, docExternalID) {
				continue
			}
			if place, err := r.placementOf(file); err != nil {
				return false, err
			} else if place != placeDrive {
				return true, nil
			}
		}
		if len(files) < lookupPageSize {
			return false, nil
		}
		after = files[len(files)-1].ID()
	}
}

// PersonalPointers returns the files with the server-owned identity of the
// document in the personal space of the instance, wherever the person moved
// them, the trash included when they come from there. A file of a drive, or in
// no known place, is not one: a personal command never touches it.
func (r *ScopeResolver) PersonalPointers(mime, docExternalID string) ([]*vfs.FileDoc, error) {
	var matches []*vfs.FileDoc
	for after := ""; ; {
		files, err := r.documentPage(mime, docExternalID, after, trustedDocumentLookup)
		if err != nil {
			return nil, err
		}
		for _, file := range files {
			if file.Type != consts.FileType || !matchesTrustedDocument(file, mime, docExternalID) {
				continue
			}
			if place, err := r.placementOf(file); err != nil {
				return nil, err
			} else if place == placePersonal {
				matches = append(matches, file)
			}
		}
		if len(files) < lookupPageSize {
			return matches, nil
		}
		after = files[len(files)-1].ID()
	}
}

type placement uint8

const (
	placePersonal placement = iota
	placeDrive
	placeUnknown
)

// placementOf tells if a pointer file is in the personal space, in a shared
// drive the instance owns, or in no known place (a missing folder, a folder
// of sharings received). A file in the trash is where it comes from.
func (r *ScopeResolver) placementOf(file *vfs.FileDoc) (placement, error) {
	if r.roots.IsFileDriveRoot(file.ID()) {
		return placeDrive, nil
	}
	if file.Trashed || file.RestorePath != "" {
		restorePath, err := r.restorePath(file)
		if err != nil || restorePath == "" {
			return placeUnknown, err
		}
		dir, err := r.inst.VFS().DirByPath(restorePath)
		if errors.Is(err, os.ErrNotExist) {
			return placeUnknown, nil
		}
		if err != nil {
			return placeUnknown, err
		}
		place, err := r.dirPlacement(dir.ID())
		if err != nil || place != placeDrive {
			return place, err
		}
		// A file trashed from a folder that became a drive later is a personal one.
		at, err := r.trashedAt(file)
		if err != nil {
			return placeUnknown, err
		}
		return r.drivePlacementAt(dir.ID(), at)
	}
	return r.dirPlacement(file.DirID)
}

// trashedAt is when a file went to the trash, with the folder that went there
// with it if any: the routes and the stack write it, else the last gesture
// stands for it.
func (r *ScopeResolver) trashedAt(file *vfs.FileDoc) (time.Time, error) {
	if file.RestorePath != "" {
		return dateOfTrash(file.CozyMetadata, file.UpdatedAt), nil
	}
	for id, depth := file.DirID, 0; depth < 256; depth++ {
		dir, err := r.inst.VFS().DirByID(id)
		if err != nil {
			return time.Time{}, err
		}
		if dir.RestorePath != "" {
			return dateOfTrash(dir.CozyMetadata, dir.UpdatedAt), nil
		}
		if dir.DirID == "" || dir.ID() == consts.TrashDirID {
			break
		}
		id = dir.DirID
	}
	return dateOfTrash(file.CozyMetadata, file.UpdatedAt), nil
}

func dateOfTrash(cozyMetadata *vfs.FilesCozyMetadata, updatedAt time.Time) time.Time {
	if cozyMetadata != nil {
		if cozyMetadata.TrashedAt != nil {
			return *cozyMetadata.TrashedAt
		}
		if !cozyMetadata.UpdatedAt.IsZero() {
			return cozyMetadata.UpdatedAt
		}
	}
	return updatedAt
}

// drivePlacementAt is the place of a folder of a drive at a time: in the drive
// if one holding it existed then and its folders have not moved since, in no
// known place if they moved (an older drive may have taken the place of a
// personal folder), else personal.
func (r *ScopeResolver) drivePlacementAt(dirID string, at time.Time) (placement, error) {
	drives, err := r.roots.DriveIDsContaining(dirID)
	if err != nil {
		return placeUnknown, err
	}
	for _, id := range drives {
		s, err := sharing.FindSharing(r.inst, id)
		if err != nil {
			return placeUnknown, err
		}
		if s.CreatedAt.After(at) {
			continue
		}
		rootID, err := s.DriveRootID()
		if err != nil {
			return placeUnknown, err
		}
		if stable, err := r.unmovedSince(dirID, rootID, at); err != nil || !stable {
			return placeUnknown, err
		}
		return placeDrive, nil
	}
	return placePersonal, nil
}

// unmovedSince tells if the folder and its ancestors up to the root of the
// drive were last written before the time: a move or a rename after it may
// have changed what the path of the folder named then.
func (r *ScopeResolver) unmovedSince(dirID, rootID string, at time.Time) (bool, error) {
	for id, depth := dirID, 0; depth < 256; depth++ {
		dir, err := r.inst.VFS().DirByID(id)
		if err != nil {
			return false, err
		}
		if dir.UpdatedAt.After(at) {
			return false, nil
		}
		if id == rootID || dir.DirID == "" {
			return true, nil
		}
		id = dir.DirID
	}
	return false, nil
}

// restorePath is the folder a file in the trash comes from: its own restore
// path, or the one of the folder that went to the trash with it.
func (r *ScopeResolver) restorePath(file *vfs.FileDoc) (string, error) {
	if file.RestorePath != "" {
		return file.RestorePath, nil
	}
	for id, depth := file.DirID, 0; depth < 256; depth++ {
		dir, err := r.inst.VFS().DirByID(id)
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if dir.RestorePath != "" {
			return dir.RestorePath, nil
		}
		if dir.DirID == "" || dir.ID() == consts.TrashDirID {
			return "", nil
		}
		id = dir.DirID
	}
	return "", nil
}

func (r *ScopeResolver) dirPlacement(dirID string) (placement, error) {
	scope, err := r.dirScope(dirID)
	switch {
	case errors.Is(err, os.ErrNotExist), errors.Is(err, sharing.ErrTrashedFile), errors.Is(err, sharing.ErrReservedSharingFolder):
		return placeUnknown, nil
	case err != nil:
		return placeUnknown, err
	case scope == ScopeDrive:
		return placeDrive, nil
	}
	return placePersonal, nil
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
	err := findWithIndex(r.inst, lookup.index, req, &files)
	return files, err
}

// findDocs is replaced by the tests.
var findDocs = couchdb.FindDocs

// findWithIndex finds the files, and defines the index when CouchDB has none
// for the request. CouchDB can acknowledge the creation of an index before
// Mango sees it (seen on 3.2): the request is tried again a few times, for
// less than a second.
func findWithIndex(db prefixer.Prefixer, index *mango.Index, req *couchdb.FindRequest, out interface{}) error {
	err := findDocs(db, consts.Files, req, out)
	if !couchdb.IsNoUsableIndexError(err) {
		return err
	}
	if err := couchdb.DefineIndex(db, index); err != nil {
		return err
	}
	for try := 0; ; try++ {
		err = findDocs(db, consts.Files, req, out)
		if !couchdb.IsNoUsableIndexError(err) || try == 3 {
			return err
		}
		time.Sleep(100 * time.Millisecond << try)
	}
}

// AllPersonalPointers returns, by document, every file with a server-owned
// pointer identity of the mime type that PersonalPointers would return.
func (r *ScopeResolver) AllPersonalPointers(mime string) (map[string][]*vfs.FileDoc, error) {
	byDocument := map[string][]*vfs.FileDoc{}
	err := r.eachTrustedPointer(mime, func(file *vfs.FileDoc) (bool, error) {
		place, err := r.placementOf(file)
		if err == nil && place == placePersonal {
			byDocument[file.Pointer.ExternalID] = append(byDocument[file.Pointer.ExternalID], file)
		}
		return false, err
	})
	return byDocument, err
}

// eachTrustedPointer calls fn once on every file with a server-owned pointer
// identity of the mime type, until it says to stop. CouchDB collates two IDs
// that differ by their bytes ("id" and "i\u200bd") as equal: the group of the
// last ID of a page is read whole, as the next page starts after it, and a
// file is called once by its file ID.
func (r *ScopeResolver) eachTrustedPointer(mime string, fn func(*vfs.FileDoc) (stop bool, err error)) error {
	for after := ""; ; {
		var page []*vfs.FileDoc
		req := &couchdb.FindRequest{
			UseIndex: couchdb.TrustedPointerFilesIndex.Request.DDoc,
			Selector: mango.And(
				mango.Gt("pointer.externalId", after),
				mango.Equal("type", consts.FileType),
				mango.Equal("mime", mime),
			),
			Sort: mango.SortBy{
				{Field: "pointer.externalId", Direction: mango.Asc},
				{Field: "_id", Direction: mango.Asc},
			},
			Limit: lookupPageSize,
		}
		if err := findWithIndex(r.inst, couchdb.TrustedPointerFilesIndex, req, &page); err != nil || len(page) == 0 {
			return err
		}
		files := page
		last := page[len(page)-1].Pointer.ExternalID
		if len(page) == lookupPageSize {
			for next := ""; ; {
				group, err := r.documentPage(mime, last, next, trustedDocumentLookup)
				if err != nil {
					return err
				}
				files = append(files, group...)
				if len(group) < lookupPageSize {
					break
				}
				next = group[len(group)-1].ID()
			}
		}
		seen := map[string]bool{}
		for _, file := range files {
			if seen[file.ID()] || file.Type != consts.FileType || !matchesTrustedDocument(file, mime, file.Pointer.ExternalID) {
				continue
			}
			seen[file.ID()] = true
			if stop, err := fn(file); err != nil || stop {
				return err
			}
		}
		if len(page) < lookupPageSize {
			return nil
		}
		after = last
	}
}

// DrivePointers returns the files with the server-owned identity of the
// document in the shared drives the instance owns: in their folders, as the
// root of a single-file drive, or in the trash when they come from there.
func (r *ScopeResolver) DrivePointers(mime, docExternalID string) ([]*vfs.FileDoc, error) {
	var matches []*vfs.FileDoc
	for after := ""; ; {
		files, err := r.documentPage(mime, docExternalID, after, trustedDocumentLookup)
		if err != nil {
			return nil, err
		}
		for _, file := range files {
			if file.Type != consts.FileType || !matchesTrustedDocument(file, mime, docExternalID) {
				continue
			}
			if place, err := r.placementOf(file); err != nil {
				return nil, err
			} else if place == placeDrive {
				matches = append(matches, file)
			}
		}
		if len(files) < lookupPageSize {
			return matches, nil
		}
		after = files[len(files)-1].ID()
	}
}

// HoldsInADrive tells if a live pointer of the document is in a shared drive
// the instance owns. Its owner sees it there: it stands for her personal
// pointer, while the drive commands keep deciding its life.
func (r *ScopeResolver) HoldsInADrive(mime, docExternalID string) (bool, error) {
	files, err := r.DrivePointers(mime, docExternalID)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(files, func(f *vfs.FileDoc) bool { return !f.Trashed }), nil
}

// DriveHolds tells if a shared drive the instance owns holds a pointer of the
// mime type, in the trash or not.
func (r *ScopeResolver) DriveHolds(s *sharing.Sharing, mime string) (bool, error) {
	var rootFiles []string
	if rule := s.FirstFilesRule(); rule != nil && s.HasFileDriveRoot() {
		rootFiles = rule.Values
	}
	found := false
	err := r.eachTrustedPointer(mime, func(file *vfs.FileDoc) (bool, error) {
		if slices.Contains(rootFiles, file.ID()) {
			found = true
			return true, nil
		}
		dirID := file.DirID
		if file.Trashed || file.RestorePath != "" {
			// The rule of the commands: trashed before the drive, it is not one.
			if place, err := r.placementOf(file); err != nil || place != placeDrive {
				return false, err
			}
			origin, err := r.restorePath(file)
			if err != nil || origin == "" {
				return false, err
			}
			dir, err := r.inst.VFS().DirByPath(origin)
			if errors.Is(err, os.ErrNotExist) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			dirID = dir.ID()
		}
		drives, err := r.roots.DriveIDsContaining(dirID)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, sharing.ErrTrashedFile) || errors.Is(err, sharing.ErrReservedSharingFolder) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		found = slices.Contains(drives, s.SID)
		return found, nil
	})
	return found, err
}
