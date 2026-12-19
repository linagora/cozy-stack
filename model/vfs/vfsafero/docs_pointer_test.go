package vfsafero_test

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/pointer"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/model/vfs/vfsafero"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/couchdb/revision"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

func TestCreateEmptyDocsPointer(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	fault := installDocsPutWitness(config.CouchClient())
	testutils.NeedCouchdb(t)
	root := t.TempDir()
	config.GetConfig().Fs.URL = &url.URL{Scheme: "file", Host: "localhost", Path: root}
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	manifest := &couchdb.JSONDoc{Type: consts.Apps, M: map[string]interface{}{
		"_id": consts.Apps + "/docs", "slug": "docs", "state": "ready", "magic_folder": "Docs",
	}}
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, manifest))
	dir, err := pointer.EnsureFolder(inst, "docs")
	require.NoError(t, err)
	require.NotNil(t, dir)
	var binding couchdb.JSONDoc
	require.NoError(t, couchdb.GetDoc(inst, consts.PointerFolders, "docs", &binding))
	binding.Type = consts.PointerFolders
	fs := inst.VFS()
	identity := vfs.Pointer{ExternalID: "docs-id", Role: "owner", AsOf: time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)}
	create := func(name string) (*vfs.FileDoc, error) {
		return vfsafero.CreateEmptyDocsPointerForTest(fs, dir, binding.Rev(), name, identity)
	}
	physicalDir := filepath.Join(root, inst.DirName(), dir.Fullpath)

	t.Run("first-revision-and-object", func(t *testing.T) {
		doc, err := create("Budget")
		require.NoError(t, err)
		require.Equal(t, 1, revision.Generation(doc.Rev()))
		var first vfs.FileDoc
		require.NoError(t, couchdb.GetDocRev(inst, consts.Files, doc.ID(), doc.Rev(), &first))
		require.Equal(t, dir.ID(), first.DirID)
		require.Equal(t, "Budget", first.Name())
		require.Equal(t, "application/vnd.twake.docs", first.Mime)
		require.Equal(t, &identity, first.Pointer)
		current, err := fs.FileByID(doc.ID())
		require.NoError(t, err)
		require.Equal(t, first.Rev(), current.Rev())
		opened, err := fs.OpenFile(&first)
		require.NoError(t, err)
		data, err := io.ReadAll(opened)
		require.NoError(t, err)
		require.NoError(t, opened.Close())
		require.Empty(t, data)
	})

	t.Run("object-before-put-with-lost-reply", func(t *testing.T) {
		const name = "Lost reply"
		witness := &docsPutWitness{
			filesPath: "/" + couchdb.EscapeCouchdbName(inst.DBPrefix()+"/"+consts.Files) + "/",
			physical:  filepath.Join(physicalDir, name),
			observed:  make(chan error, 1),
		}
		fault.Store(witness)
		t.Cleanup(func() { fault.Store(nil) })
		lostIdentity := identity
		lostIdentity.ExternalID = "docs-id-lost-reply"
		doc, err := vfsafero.CreateEmptyDocsPointerForTest(fs, dir, binding.Rev(), name, lostIdentity)
		fault.Store(nil)
		require.ErrorContains(t, err, "uncertain Docs pointer creation")
		require.Nil(t, doc)
		select {
		case observed := <-witness.observed:
			require.NoError(t, observed, "the object must be empty and readable before the Files PUT")
		default:
			t.Fatal("the first Files PUT was not observed")
		}
		stored, err := fs.FileByPath(dir.Fullpath + "/" + name)
		require.NoError(t, err)
		require.Equal(t, 1, revision.Generation(stored.Rev()))
		require.Equal(t, &lostIdentity, stored.Pointer)
		entries, err := os.ReadDir(physicalDir)
		require.NoError(t, err)
		require.Len(t, entries, 2)
		require.Equal(t, name, entries[1].Name())
		var all []vfs.FileDoc
		require.NoError(t, couchdb.GetAllDocs(inst, consts.Files, nil, &all))
		var names []string
		for _, d := range all {
			if d.Type == consts.FileType {
				names = append(names, d.Name())
			}
		}
		require.ElementsMatch(t, []string{"Budget", name}, names)
	})

	t.Run("physical-collision", func(t *testing.T) {
		physical := filepath.Join(physicalDir, "Already there")
		require.NoError(t, os.WriteFile(physical, []byte("keep"), 0600))
		doc, err := create("Already there")
		require.ErrorIs(t, err, os.ErrExist)
		require.Nil(t, doc)
		data, err := os.ReadFile(physical)
		require.NoError(t, err)
		require.Equal(t, "keep", string(data))
		_, err = fs.FileByPath(dir.Fullpath + "/Already there")
		require.ErrorIs(t, err, os.ErrNotExist)
	})

	t.Run("changed-binding", func(t *testing.T) {
		other, err := vfs.Mkdir(fs, "/Other", nil)
		require.NoError(t, err)
		observedRev := binding.Rev()
		binding.M["directory_id"] = other.ID()
		require.NoError(t, couchdb.UpdateDoc(inst, &binding))
		for _, attempt := range []struct {
			name string
			dir  *vfs.DirDoc
			rev  string
		}{
			{"Stale snapshot", other, observedRev},
			{"Wrong folder", dir, binding.Rev()},
		} {
			doc, err := vfsafero.CreateEmptyDocsPointerForTest(fs, attempt.dir, attempt.rev, attempt.name, identity)
			require.Error(t, err)
			require.Nil(t, doc)
			for _, d := range []*vfs.DirDoc{dir, other} {
				_, err := fs.FileByPath(d.Fullpath + "/" + attempt.name)
				require.ErrorIs(t, err, os.ErrNotExist)
				_, err = os.Lstat(filepath.Join(root, inst.DirName(), d.Fullpath, attempt.name))
				require.ErrorIs(t, err, os.ErrNotExist)
			}
		}
		var stored couchdb.JSONDoc
		require.NoError(t, couchdb.GetDoc(inst, consts.PointerFolders, "docs", &stored))
		require.Equal(t, binding.Rev(), stored.Rev())
		require.Equal(t, other.ID(), stored.M["directory_id"])
	})

	t.Run("noncanonical-folder-and-invalid-date", func(t *testing.T) {
		other, err := fs.DirByID(binding.M["directory_id"].(string))
		require.NoError(t, err)
		invalidDate := identity
		invalidDate.AsOf = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
		_, err = vfsafero.CreateEmptyDocsPointerForTest(fs, other, binding.Rev(), "Invalid date", invalidDate)
		require.Error(t, err)
		physical := filepath.Join(root, inst.DirName(), other.Fullpath)
		other.Fullpath += "/."
		require.NoError(t, couchdb.UpdateDoc(inst, other))
		_, err = vfsafero.CreateEmptyDocsPointerForTest(fs, other, binding.Rev(), "Invalid directory", identity)
		require.Error(t, err)
		entries, err := os.ReadDir(physical)
		require.NoError(t, err)
		require.Empty(t, entries)
		for _, name := range []string{"Invalid date", "Invalid directory"} {
			exists, err := fs.DirChildExists(other.ID(), name)
			require.NoError(t, err)
			require.False(t, exists)
		}
	})
}

type docsPutWitness struct {
	filesPath string
	physical  string
	observed  chan error
}

// Install on the fresh test client before GetTestInstance starts background
// triggers. Only the atomic fault selector changes while the stack is running.
func installDocsPutWitness(client *http.Client) *atomic.Pointer[docsPutWitness] {
	var fault atomic.Pointer[docsPutWitness]
	next := client.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	client.Transport = pointerRoundTripper(func(req *http.Request) (*http.Response, error) {
		witness := fault.Load()
		if witness == nil || req.Method != http.MethodPut || !strings.HasPrefix(req.URL.Path, witness.filesPath) {
			return next.RoundTrip(req)
		}
		data, observed := os.ReadFile(witness.physical)
		if observed == nil && len(data) != 0 {
			observed = errors.New("nonempty pointer object")
		}
		select {
		case witness.observed <- observed:
		default:
		}
		res, err := next.RoundTrip(req)
		if err != nil || res.StatusCode != http.StatusCreated {
			return res, err
		}
		_ = res.Body.Close()
		return nil, errors.New("test: lost Files response")
	})
	return &fault
}

type pointerRoundTripper func(*http.Request) (*http.Response, error)

func (f pointerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
