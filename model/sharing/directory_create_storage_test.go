package sharing

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

type directoryCreateStorageTransport func(*http.Request) (*http.Response, error)

func (transport directoryCreateStorageTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

func TestSharingDirectoryCreateStorageOnIndexFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	cfg := config.GetConfig()
	originalFS := cfg.Fs.URL
	storage := t.TempDir()
	cfg.Fs.URL = &url.URL{Scheme: "file", Host: "localhost", Path: storage}
	t.Cleanup(func() { cfg.Fs.URL = originalFS })
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	fs := inst.VFS()
	s := &Sharing{SID: uuidv7(), Rules: []Rule{{
		Title: "Shared folder", DocType: consts.Files, Values: []string{uuidv7()},
	}}}
	root, err := s.CreateDirForSharing(inst, &s.Rules[0], consts.RootDirID)
	require.NoError(t, err)
	databasePath := func(doctype string) string {
		return "/" + url.PathEscape(couchdb.EscapeCouchdbName(inst.DBPrefix()+"/"+doctype))
	}
	newBatch := func(id, name string) DocsList {
		const rev = "4fff5291a41bf1f493460d2070694c5a"
		return DocsList{{
			"_id": id, "type": consts.DirType, "dir_id": root.ID(), "name": name,
			"_rev": "1-" + rev, "_revisions": map[string]interface{}{
				"start": float64(1), "ids": []interface{}{rev},
			},
		}}
	}
	var interruption = errors.New("test: selected CouchDB write interrupted before send")
	applyWithWriteFailure := func(t *testing.T, docs DocsList, method, path string) {
		t.Helper()
		original := cfg.CouchDB.Client
		client := *original
		transport := client.Transport
		if transport == nil {
			transport = http.DefaultTransport
		}
		client.Transport = directoryCreateStorageTransport(func(req *http.Request) (*http.Response, error) {
			if req.Method == method && req.URL.EscapedPath() == path {
				return nil, interruption
			}
			return transport.RoundTrip(req)
		})
		cfg.CouchDB.Client = &client
		defer func() { cfg.CouchDB.Client = original }()
		err := s.ApplyBulkFiles(inst, docs)
		require.ErrorContains(t, err, interruption.Error())
		var couchErr *couchdb.Error
		require.ErrorAs(t, err, &couchErr)
		require.Equal(t, "no_couch", couchErr.Name)
		require.Equal(t, http.StatusServiceUnavailable, couchErr.StatusCode)
	}

	t.Run("KeepStorageWhenSharingIndexWriteFails", func(t *testing.T) {
		id := uuidv7()
		const name = "Committed child"
		sharedID := consts.Files + "/" + id
		docs := newBatch(id, name)
		applyWithWriteFailure(t, docs, http.MethodPut, databasePath(consts.Shared)+"/"+url.PathEscape(sharedID))

		dir, err := fs.DirByID(id)
		require.NoError(t, err)
		require.Equal(t, root.ID(), dir.DirID)
		require.Equal(t, docs[0]["_rev"], dir.Rev())
		physical, err := os.Stat(filepath.Join(storage, inst.DirName(), root.Fullpath, name))
		require.NoError(t, err)
		require.True(t, physical.IsDir())
		var ref SharedRef
		err = couchdb.GetDoc(inst, consts.Shared, sharedID, &ref)
		require.True(t, couchdb.IsNotFoundError(err), "%v", err)
	})

	t.Run("RollBackStorageWhenFilesWriteNeverSends", func(t *testing.T) {
		id := uuidv7()
		const name = "Not written"
		applyWithWriteFailure(t, newBatch(id, name), http.MethodPost, databasePath(consts.Files)+"/_bulk_docs")

		_, err := fs.DirByID(id)
		require.ErrorIs(t, err, os.ErrNotExist)
		_, err = os.Stat(filepath.Join(storage, inst.DirName(), root.Fullpath, name))
		require.ErrorIs(t, err, os.ErrNotExist)
	})

	t.Run("DoNotAdoptAnExistingLocalDirectory", func(t *testing.T) {
		dir, err := vfs.Mkdir(fs, "/Local child", nil)
		require.NoError(t, err)
		require.NoError(t, s.ApplyBulkFiles(inst, newBatch(dir.ID(), "Incoming child")))

		stored, err := fs.DirByID(dir.ID())
		require.NoError(t, err)
		require.Equal(t, dir.Rev(), stored.Rev())
		require.Equal(t, dir.Fullpath, stored.Fullpath)
		var ref SharedRef
		err = couchdb.GetDoc(inst, consts.Shared, consts.Files+"/"+dir.ID(), &ref)
		require.True(t, couchdb.IsNotFoundError(err), "%v", err)
	})
}
