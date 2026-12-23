package vfsafero

import (
	"crypto/md5"
	"errors"
	"fmt"
	"os"
	"path"
	"time"
	"unicode/utf8"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/lock"
	"github.com/gofrs/uuid/v5"
	"github.com/spf13/afero"
)

var errPointerDestination = errors.New("pointer destination no longer matches the binding")
var errPointerCreateUncertain = errors.New("uncertain pointer creation; do not retry or remove the object")
var errPointerCleanup = errors.New("pointer was not published but storage cleanup failed")

type pointerFolderSnapshot struct {
	bindingRev string
	dirID      string
	dirRev     string
}

// pointerWriteAssurance records preconditions established independently of
// the command. Do not infer either from a path, process-local lock, or HTTP status.
type pointerWriteAssurance struct {
	// All writers to this storage root are in this Stack and use its VFS lock.
	exclusiveStorage bool
	// The PUT reaches CouchDB without any intermediary able to replay it.
	directCouchDB bool
}

// CreatePersonalPointer is an Afero-only operation, not part of vfs.VFS.
// The command holds exclusive inventory through return. Its final privacy
// check runs under the VFS lock and must not re-enter the VFS.
// Do not infer rollback safety from that reservation.
func (afs *aferoVFS) CreatePersonalPointer(origin, slug, mime string, dir *vfs.DirDoc, bindingRev, name string, pointer vfs.Pointer, checkPrivacy func() error) (*vfs.FileDoc, error) {
	if dir == nil || checkPrivacy == nil || !lock.IsInMemoryReadWrite(afs.mu) {
		return nil, errPointerDestination
	}
	expected := pointerFolderSnapshot{bindingRev: bindingRev, dirID: dir.ID(), dirRev: dir.Rev()}
	file, err := afs.createEmptyPersonalPointer(origin, slug, mime, expected, name, pointer, pointerWriteAssurance{}, checkPrivacy)
	// Keep the outcome, not raw storage paths or CouchDB responses.
	switch {
	case err == nil:
		return file, nil
	case errors.Is(err, errPointerCreateUncertain):
		return nil, errPointerCreateUncertain
	case errors.Is(err, errPointerCleanup):
		return nil, errPointerCleanup
	default:
		return nil, errors.New("personal pointer not created")
	}
}

// createEmptyPersonalPointer resolves an existing app binding under the Afero
// lock. The caller must supply the destination instance's canonical page URL,
// appSlug and mediaType independently of the command, authorize creation, and
// keep the binding and ancestry stable through the first Files PUT.
func (afs *aferoVFS) createEmptyPersonalPointer(instanceURL, appSlug, mediaType string, expected pointerFolderSnapshot, name string, pointer vfs.Pointer, assurance pointerWriteAssurance, checkPrivacy func() error) (*vfs.FileDoc, error) {
	if !afs.osFS || instanceURL == "" || appSlug == "" || expected.bindingRev == "" || expected.dirID == "" || expected.dirRev == "" {
		return nil, errPointerDestination
	}
	if mediaType == "" || !utf8.ValidString(name) || pointer.ExternalID == "" || !utf8.ValidString(pointer.ExternalID) ||
		!utf8.ValidString(pointer.Role) || pointer.CopyOf != "" {
		return nil, errors.New("invalid initial pointer")
	}
	// RFC 3339 offsets have minute precision; reject an offset that would
	// change the instant on readback. Keep the existing UTC year bounds.
	_, offset := pointer.AsOf.Zone()
	if year := pointer.AsOf.UTC().Year(); offset%60 != 0 || year < 0 || year > 9999 {
		return nil, errors.New("invalid initial pointer timestamp")
	}
	if _, err := pointer.AsOf.MarshalJSON(); err != nil {
		return nil, err
	}
	if err := afs.mu.Lock(); err != nil {
		return nil, err
	}
	defer afs.mu.Unlock()

	var binding couchdb.JSONDoc
	if err := couchdb.GetDoc(afs, consts.PointerFolders, appSlug, &binding); err != nil {
		return nil, err
	}
	dirID, ok := binding.M["directory_id"].(string)
	if !ok || dirID != expected.dirID || dirID == consts.RootDirID || dirID == consts.TrashDirID || binding.Rev() != expected.bindingRev {
		return nil, errPointerDestination
	}
	current, err := afs.Indexer.DirByID(dirID)
	if err != nil {
		return nil, err
	}
	if current.ID() != dirID || current.Rev() != expected.dirRev || current.RestorePath != "" ||
		current.Fullpath == "/" || vfs.IsInTrash(current.Fullpath) || !path.IsAbs(current.Fullpath) ||
		path.Clean(current.Fullpath) != current.Fullpath {
		return nil, errPointerDestination
	}

	mime, class := vfs.ExtractMimeAndClass(mediaType)
	empty := md5.Sum(nil)
	doc, err := vfs.NewFileDoc(name, current.ID(), 0, empty[:], mime, class, time.Now(), false, false, false, nil)
	if err != nil {
		return nil, err
	}
	doc.Pointer = &pointer
	doc.CozyMetadata = vfs.NewCozyMetadata(instanceURL)
	doc.CozyMetadata.CreatedByApp = appSlug
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	doc.SetID(id.String())
	if _, _, _, err := vfs.CheckAvailableDiskSpace(afs, doc); err != nil {
		return nil, err
	}
	filePath, err := doc.Path(afs.Indexer)
	if err != nil {
		return nil, err
	}
	if filePath != path.Join(current.Fullpath, name) {
		return nil, errPointerDestination
	}
	exists, err := afs.Indexer.DirChildExists(doc.DirID, doc.Name())
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, os.ErrExist
	}
	vfs.SetAntivirusScan(afs.GetContextName(), nil, doc)

	// The ordinary upload path publishes Files before moving the physical
	// file and strips Pointer. Use an exclusive target before the first PUT.
	// A later refusal would already leave an object on unconfirmed storage.
	if err := checkPrivacy(); err != nil {
		return nil, err
	}
	f, err := afs.fs.OpenFile(filePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return nil, os.ErrExist
	}
	if err != nil {
		return nil, err
	}
	created, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errPointerCleanup, errors.Join(err, f.Close()))
	}
	canRemove := assurance.exclusiveStorage && lock.IsInMemoryReadWrite(afs.mu)
	abort := func(cause error) error {
		return afs.abortPointerCreate(filePath, created, cause, canRemove)
	}
	read, err := afs.fs.Open(filePath)
	if err != nil {
		failure := abort(err)
		return nil, errors.Join(failure, f.Close())
	}
	// Keep the verified inode alive while the PUT is outstanding.
	defer read.Close()
	readInfo, err := read.Stat()
	if err == nil && (!os.SameFile(created, readInfo) || readInfo.Size() != 0) {
		err = errors.New("pointer storage changed before the Files PUT")
	}
	if err != nil {
		failure := abort(err)
		return nil, errors.Join(failure, f.Close())
	}
	if err := f.Close(); err != nil {
		return nil, abort(err)
	}
	if err := couchdb.CreateNamedDocWithWriteOutcome(afs, doc); err != nil {
		if couchdb.IsRequestNotSent(err) || (assurance.directCouchDB && couchdb.IsCreateRejectionResponse(err)) {
			return nil, abort(err)
		}
		return nil, fmt.Errorf("%w: %w", errPointerCreateUncertain, err)
	}
	return doc, nil
}

// Called under afs.mu after a known non-commit. Leave a changed path alone.
func (afs *aferoVFS) abortPointerCreate(filePath string, created os.FileInfo, cause error, canRemove bool) error {
	lstater, ok := afs.fs.(afero.Lstater)
	if !canRemove || !ok {
		return fmt.Errorf("%w: %w", errPointerCleanup, cause)
	}
	current, inspectedLink, err := lstater.LstatIfPossible(filePath)
	if errors.Is(err, os.ErrNotExist) {
		return cause
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errPointerCleanup, errors.Join(cause, err))
	}
	if !inspectedLink || !current.Mode().IsRegular() || !os.SameFile(created, current) || current.Size() != 0 {
		return fmt.Errorf("%w: %w", errPointerCleanup, cause)
	}
	if err := afs.fs.Remove(filePath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %w", errPointerCleanup, errors.Join(cause, err))
	}
	return cause
}
