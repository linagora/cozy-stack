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

var errDocsPointerDestination = errors.New("Docs pointer destination no longer matches the binding")
var errDocsPointerCreateUncertain = errors.New("uncertain Docs pointer creation; do not retry or remove the object")
var errDocsPointerCleanup = errors.New("Docs pointer was not published but storage cleanup failed")

// docsPointerWriteAssurance records preconditions established independently of
// the command. Do not infer either from a path, process-local lock, or HTTP status.
type docsPointerWriteAssurance struct {
	// All writers to this storage root are in this Stack and use its VFS lock.
	exclusiveStorage bool
	// The PUT reaches CouchDB without any intermediary able to replay it.
	directCouchDB bool
}

// createEmptyDocsPointer is the storage half of an initial personal write. It
// rechecks the supplied binding and folder snapshots under the Afero lock. It
// has no production caller: those snapshots do not establish privacy. Before
// wiring it, the writer must hold the binding and file/ancestor exposure checks
// valid through the Files publication, and decide whether creation is allowed.
func (afs *aferoVFS) createEmptyDocsPointer(dir *vfs.DirDoc, bindingRev, name string, pointer vfs.Pointer, assurance docsPointerWriteAssurance) (*vfs.FileDoc, error) {
	if !afs.osFS || dir == nil || dir.ID() == "" || dir.ID() == consts.RootDirID || dir.Rev() == "" || bindingRev == "" {
		return nil, errDocsPointerDestination
	}
	if !utf8.ValidString(name) || pointer.ExternalID == "" || !utf8.ValidString(pointer.ExternalID) ||
		!utf8.ValidString(pointer.Role) || pointer.CopyOf != "" {
		return nil, errors.New("invalid initial Docs pointer")
	}
	pointer.AsOf = pointer.AsOf.UTC()
	if _, err := pointer.AsOf.MarshalJSON(); err != nil {
		return nil, err
	}
	if err := afs.mu.Lock(); err != nil {
		return nil, err
	}
	defer afs.mu.Unlock()

	var binding couchdb.JSONDoc
	if err := couchdb.GetDoc(afs, consts.PointerFolders, "docs", &binding); err != nil {
		return nil, err
	}
	if binding.Rev() != bindingRev || binding.M["directory_id"] != dir.ID() {
		return nil, errDocsPointerDestination
	}
	current, err := afs.Indexer.DirByID(dir.ID())
	if err != nil {
		return nil, err
	}
	if current.Rev() != dir.Rev() || current.Fullpath != dir.Fullpath || current.RestorePath != "" ||
		current.Fullpath == "/" || vfs.IsInTrash(current.Fullpath) || !path.IsAbs(current.Fullpath) ||
		path.Clean(current.Fullpath) != current.Fullpath {
		return nil, errDocsPointerDestination
	}

	mime, class := vfs.ExtractMimeAndClass("application/vnd.twake.docs")
	empty := md5.Sum(nil)
	doc, err := vfs.NewFileDoc(name, current.ID(), 0, empty[:], mime, class, time.Now(), false, false, false, nil)
	if err != nil {
		return nil, err
	}
	doc.Pointer = &pointer
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	doc.SetID(id.String())
	if _, _, _, err := vfs.CheckAvailableDiskSpace(afs, doc); err != nil {
		return nil, err
	}
	filename, err := doc.Path(afs.Indexer)
	if err != nil {
		return nil, err
	}
	if filename != path.Join(current.Fullpath, name) {
		return nil, errDocsPointerDestination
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
	f, err := afs.fs.OpenFile(filename, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, os.ErrExist) {
		return nil, os.ErrExist
	}
	if err != nil {
		return nil, err
	}
	created, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errDocsPointerCleanup, errors.Join(err, f.Close()))
	}
	canRemove := assurance.exclusiveStorage && lock.IsInMemoryReadWrite(afs.mu)
	abort := func(cause error) error {
		return afs.abortDocsPointerCreate(filename, created, cause, canRemove)
	}
	read, err := afs.fs.Open(filename)
	if err != nil {
		failure := abort(err)
		return nil, errors.Join(failure, f.Close())
	}
	// Keep the verified inode alive while the PUT is outstanding.
	defer read.Close()
	readInfo, err := read.Stat()
	if err == nil && (!os.SameFile(created, readInfo) || readInfo.Size() != 0) {
		err = errors.New("Docs pointer storage changed before the Files PUT")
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
		return nil, fmt.Errorf("%w: %w", errDocsPointerCreateUncertain, err)
	}
	return doc, nil
}

// Called under afs.mu after a known non-commit. Leave a changed path alone.
func (afs *aferoVFS) abortDocsPointerCreate(filename string, created os.FileInfo, cause error, canRemove bool) error {
	lstater, ok := afs.fs.(afero.Lstater)
	if !canRemove || !ok {
		return fmt.Errorf("%w: %w", errDocsPointerCleanup, cause)
	}
	current, inspectedLink, err := lstater.LstatIfPossible(filename)
	if errors.Is(err, os.ErrNotExist) {
		return cause
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errDocsPointerCleanup, errors.Join(cause, err))
	}
	if !inspectedLink || !current.Mode().IsRegular() || !os.SameFile(created, current) || current.Size() != 0 {
		return fmt.Errorf("%w: %w", errDocsPointerCleanup, cause)
	}
	if err := afs.fs.Remove(filename); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: %w", errDocsPointerCleanup, errors.Join(cause, err))
	}
	return cause
}
