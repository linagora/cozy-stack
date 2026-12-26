package vfs_test

import (
	"errors"
	"io"
	iofs "io/fs"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/model/vfs/vfsafero"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

// withVersions gives the test a database of versions, dropped at its end: the
// tests that come after it check their versions with a fsck.
func withVersions(t *testing.T, fs vfs.VFS) {
	t.Helper()
	require.NoError(t, couchdb.EnsureDBExist(fs, consts.FilesVersions))
	t.Cleanup(func() { _ = couchdb.DeleteDB(fs, consts.FilesVersions) })
}

func writeAferoFile(t *testing.T, fs vfs.VFS, name, content string, olddoc *vfs.FileDoc) *vfs.FileDoc {
	t.Helper()
	doc, err := vfs.NewFileDoc(name, consts.RootDirID, int64(len(content)), nil, "text/plain", "text", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	if olddoc != nil {
		doc.SetID(olddoc.ID())
		doc.SetRev(olddoc.Rev())
	}
	f, err := fs.CreateFile(doc, olddoc)
	require.NoError(t, err)
	_, err = io.WriteString(f, content)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	stored, err := fs.FileByID(doc.ID())
	require.NoError(t, err)
	return stored
}

func readAferoFile(t *testing.T, fs vfs.VFS, id string) string {
	t.Helper()
	doc, err := fs.FileByID(id)
	require.NoError(t, err)
	f, err := fs.OpenFile(doc)
	require.NoError(t, err)
	content, err := io.ReadAll(f)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	return string(content)
}

// DestroyFile of a document read before a new content keeps that content.
func TestAferoDestroyFileRefusesAStaleDocument(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	fs := makeAferoFS(t)
	withVersions(t, fs)
	stale := writeAferoFile(t, fs, "stale.txt", "", nil)
	writeAferoFile(t, fs, "stale.txt", "Hello", stale)

	require.ErrorIs(t, fs.DestroyFile(stale), vfs.ErrConflict)
	require.Equal(t, "Hello", readAferoFile(t, fs, stale.ID()))
}

// A rename CouchDB rejects leaves the content where the document says it is.
func TestAferoRejectedRenameMovesTheContentBack(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	fs := makeAferoFS(t)
	withVersions(t, fs)
	stale := writeAferoFile(t, fs, "plan.txt", "Hello", nil)
	tags := []string{"changed"}
	_, err := vfs.ModifyFileMetadata(fs, stale.Clone().(*vfs.FileDoc), &vfs.DocPatch{Tags: &tags})
	require.NoError(t, err)

	name := "budget.txt"
	_, err = vfs.ModifyFileMetadata(fs, stale, &vfs.DocPatch{Name: &name})
	require.True(t, couchdb.IsConflictError(err))
	require.Equal(t, "Hello", readAferoFile(t, fs, stale.ID()))
}

// unreadableIndex cannot read a file: CouchDB is away.
type unreadableIndex struct{ vfs.Indexer }

func (unreadableIndex) FileByID(string) (*vfs.FileDoc, error) {
	return nil, errors.New("couchdb away")
}

// DestroyFile removes nothing when it cannot read the document again.
func TestAferoDestroyFileWithoutTheDocumentRemovesNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	db := &contexter{0, "swift.testvfs.example.org", "swift.testvfs.example.org", "cozy_beta"}
	mu := config.Lock().ReadWrite(db, "vfs-afero-test")
	storage := t.TempDir()
	fs := makeAferoFSAt(t, db, mu, storage, "io.cozy.vfs.test")
	withVersions(t, fs)
	doc := writeAferoFile(t, fs, "kept.txt", "Hello", nil)

	away, err := vfsafero.New(db, unreadableIndex{vfs.NewCouchdbIndexer(db)}, &diskImpl{}, mu,
		&url.URL{Scheme: "file", Host: "localhost", Path: storage}, "io.cozy.vfs.test")
	require.NoError(t, err)
	require.Error(t, away.DestroyFile(doc))
	require.Equal(t, "Hello", readAferoFile(t, fs, doc.ID()))
}

// A document already destroyed leaves nothing to remove: a destroy delivered
// again does not remove the content of the file that took its name since.
func TestAferoDestroyFileOfAGoneDocumentKeepsTheNewFile(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	fs := makeAferoFS(t)
	withVersions(t, fs)
	gone := writeAferoFile(t, fs, "taken-again.txt", "Old", nil)
	require.NoError(t, fs.DestroyFile(gone))
	again := writeAferoFile(t, fs, "taken-again.txt", "New", nil)

	require.Error(t, fs.DestroyFile(gone))
	require.Equal(t, "New", readAferoFile(t, fs, again.ID()))
}

// A missing database of files is no proof the document is gone: DestroyFile
// removes nothing (R1 of linagora/cozy-stack#5748).
func TestAferoDestroyFileWithoutTheDatabaseRemovesNothing(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	db := &contexter{0, "swift.testvfs.example.org", "swift.testvfs.example.org", "cozy_beta"}
	mu := config.Lock().ReadWrite(db, "vfs-afero-test")
	storage := t.TempDir()
	fs := makeAferoFSAt(t, db, mu, storage, "io.cozy.vfs.test")
	withVersions(t, fs)
	doc := writeAferoFile(t, fs, "kept-without-db.txt", "Hello", nil)

	// The same storage, under a prefix whose database of files does not exist.
	noDB := &contexter{0, "swift.testvfs.example.org", "no-files-database-prefix", "cozy_beta"}
	away, err := vfsafero.New(noDB, vfs.NewCouchdbIndexer(noDB), &diskImpl{}, mu,
		&url.URL{Scheme: "file", Host: "localhost", Path: storage}, "io.cozy.vfs.test")
	require.NoError(t, err)
	require.Error(t, away.DestroyFile(doc))
	require.Equal(t, "Hello", readAferoFile(t, fs, doc.ID()))
}

// takenBackIndex rejects the update, after something took the old place of
// the content.
type takenBackIndex struct {
	vfs.Indexer
	storage string
}

func (i takenBackIndex) UpdateFileDoc(olddoc, newdoc *vfs.FileDoc) error {
	_ = filepath.WalkDir(i.storage, func(p string, d iofs.DirEntry, err error) error {
		if err == nil && d.Name() == newdoc.DocName {
			_ = os.WriteFile(filepath.Join(filepath.Dir(p), olddoc.DocName), []byte("other"), 0o600)
		}
		return nil
	})
	// As the files database does when it rejects the update.
	newdoc.SetID(olddoc.ID())
	newdoc.SetRev(olddoc.Rev())
	return &couchdb.Error{StatusCode: 409, Name: "conflict", Reason: "Document update conflict."}
}

// A move back that fails is reported with the conflict (R3 of
// linagora/cozy-stack#5748).
func TestAferoFailedMoveBackIsReported(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	db := &contexter{0, "swift.testvfs.example.org", "swift.testvfs.example.org", "cozy_beta"}
	mu := config.Lock().ReadWrite(db, "vfs-afero-test")
	storage := t.TempDir()
	fs := makeAferoFSAt(t, db, mu, storage, "io.cozy.vfs.test")
	withVersions(t, fs)
	doc := writeAferoFile(t, fs, "taken.txt", "Hello", nil)

	rejecting, err := vfsafero.New(db, takenBackIndex{vfs.NewCouchdbIndexer(db), storage}, &diskImpl{}, mu,
		&url.URL{Scheme: "file", Host: "localhost", Path: storage}, "io.cozy.vfs.test")
	require.NoError(t, err)
	name := "moved.txt"
	_, err = vfs.ModifyFileMetadata(rejecting, doc, &vfs.DocPatch{Name: &name})
	require.True(t, couchdb.IsConflictError(err))
	require.ErrorContains(t, err, "cannot move the content of "+doc.ID()+" back")
}

// laterConflictIndex writes the file, then meets a conflict on another
// document, as the sharing indexer can on io.cozy.shared.
type laterConflictIndex struct{ vfs.Indexer }

func (i laterConflictIndex) UpdateFileDoc(olddoc, newdoc *vfs.FileDoc) error {
	if err := i.Indexer.UpdateFileDoc(olddoc, newdoc); err != nil {
		return err
	}
	return &couchdb.Error{StatusCode: 409, Name: "conflict", Reason: "Document update conflict."}
}

// A conflict after the file was written leaves the content at its new place.
func TestAferoConflictAfterTheRenameKeepsTheContent(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	db := &contexter{0, "swift.testvfs.example.org", "swift.testvfs.example.org", "cozy_beta"}
	mu := config.Lock().ReadWrite(db, "vfs-afero-test")
	storage := t.TempDir()
	fs := makeAferoFSAt(t, db, mu, storage, "io.cozy.vfs.test")
	withVersions(t, fs)
	doc := writeAferoFile(t, fs, "plan.txt", "Hello", nil)

	shared, err := vfsafero.New(db, laterConflictIndex{vfs.NewCouchdbIndexer(db)}, &diskImpl{}, mu,
		&url.URL{Scheme: "file", Host: "localhost", Path: storage}, "io.cozy.vfs.test")
	require.NoError(t, err)
	name := "budget.txt"
	_, err = vfs.ModifyFileMetadata(shared, doc, &vfs.DocPatch{Name: &name})
	require.True(t, couchdb.IsConflictError(err))
	require.Equal(t, "Hello", readAferoFile(t, fs, doc.ID()), "the file is renamed, and its content with it")
}
