package vfs_test

import (
	"io"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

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
	require.NoError(t, couchdb.EnsureDBExist(fs, consts.FilesVersions))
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
	require.NoError(t, couchdb.EnsureDBExist(fs, consts.FilesVersions))
	stale := writeAferoFile(t, fs, "plan.txt", "Hello", nil)
	tags := []string{"changed"}
	_, err := vfs.ModifyFileMetadata(fs, stale.Clone().(*vfs.FileDoc), &vfs.DocPatch{Tags: &tags})
	require.NoError(t, err)

	name := "budget.txt"
	_, err = vfs.ModifyFileMetadata(fs, stale, &vfs.DocPatch{Name: &name})
	require.True(t, couchdb.IsConflictError(err))
	require.Equal(t, "Hello", readAferoFile(t, fs, stale.ID()))
}
