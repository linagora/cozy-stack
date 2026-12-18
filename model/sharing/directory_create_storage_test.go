package sharing

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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
	applyWithTransport := func(docs DocsList, roundTrip func(http.RoundTripper, *http.Request) (*http.Response, error)) error {
		original := cfg.CouchDB.Client
		client := *original
		transport := client.Transport
		if transport == nil {
			transport = http.DefaultTransport
		}
		client.Transport = directoryCreateStorageTransport(func(req *http.Request) (*http.Response, error) {
			return roundTrip(transport, req)
		})
		cfg.CouchDB.Client = &client
		defer func() { cfg.CouchDB.Client = original }()
		return s.ApplyBulkFiles(inst, docs)
	}
	assertMissingSharingIndex := func(t *testing.T, id string) {
		t.Helper()
		var ref SharedRef
		err := couchdb.GetDoc(inst, consts.Shared, consts.Files+"/"+id, &ref)
		require.True(t, couchdb.IsNotFoundError(err), "%v", err)
	}
	assertUnavailable := func(t *testing.T, err, cause error) {
		t.Helper()
		var couchErr *couchdb.Error
		require.ErrorAs(t, err, &couchErr)
		require.Equal(t, "no_couch", couchErr.Name)
		require.Equal(t, http.StatusServiceUnavailable, couchErr.StatusCode)
		require.ErrorIs(t, couchErr.Original, cause)
	}

	t.Run("KeepStorageWhenSharingIndexWriteFails", func(t *testing.T) {
		id := uuidv7()
		const name = "Committed child"
		sharedID := consts.Files + "/" + id
		docs := newBatch(id, name)
		interrupted := errors.New("test: sharing-index write interrupted")
		err := applyWithTransport(docs, func(upstream http.RoundTripper, req *http.Request) (*http.Response, error) {
			if req.Method == http.MethodPut && req.URL.EscapedPath() == databasePath(consts.Shared)+"/"+url.PathEscape(sharedID) {
				return nil, interrupted
			}
			return upstream.RoundTrip(req)
		})
		assertUnavailable(t, err, interrupted)

		dir, err := fs.DirByID(id)
		require.NoError(t, err)
		require.Equal(t, root.ID(), dir.DirID)
		require.Equal(t, docs[0]["_rev"], dir.Rev())
		physical, err := os.Stat(filepath.Join(storage, inst.DirName(), root.Fullpath, name))
		require.NoError(t, err)
		require.True(t, physical.IsDir())
		assertMissingSharingIndex(t, id)
	})

	for _, tc := range []struct {
		name         string
		willCommit   bool
		willRedirect bool
	}{
		{name: "FilesResponseLostAfterCommit", willCommit: true},
		{name: "FilesWriteOutcomeUnknownWithoutCommit"},
		{name: "FilesRedirectAfterCommit", willCommit: true, willRedirect: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := uuidv7()
			docs := newBatch(id, tc.name)
			var lost error = errors.New("test: files bulk outcome unknown")
			if !tc.willCommit {
				// A custom transport's dial-shaped error cannot prove a non-send.
				lost = &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
			}
			redirected := false
			err := applyWithTransport(docs, func(upstream http.RoundTripper, req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/not-the-original-write" {
					redirected = true
					return nil, errors.New("test: an uncertain write must not be replayed via a redirect")
				}
				if req.Method != http.MethodPost || req.URL.EscapedPath() != databasePath(consts.Files)+"/_bulk_docs" {
					return upstream.RoundTrip(req)
				}
				if tc.willCommit {
					res, err := upstream.RoundTrip(req)
					if err != nil || res.StatusCode != http.StatusCreated {
						return res, err
					}
					_ = res.Body.Close()
				}
				if tc.willRedirect {
					return &http.Response{StatusCode: http.StatusTemporaryRedirect, Request: req,
						Header: http.Header{"Location": {"/not-the-original-write"}}, Body: io.NopCloser(strings.NewReader(""))}, nil
				}
				return nil, lost
			})
			if tc.willRedirect {
				var couchErr *couchdb.Error
				require.ErrorAs(t, err, &couchErr)
				require.Equal(t, http.StatusTemporaryRedirect, couchErr.StatusCode)
				require.False(t, redirected)
			} else {
				assertUnavailable(t, err, lost)
			}
			dir, err := fs.DirByID(id)
			if tc.willCommit {
				require.NoError(t, err)
				require.Equal(t, docs[0]["_rev"], dir.Rev())
				require.Equal(t, root.ID(), dir.DirID)
			} else {
				require.ErrorIs(t, err, os.ErrNotExist)
			}
			require.DirExists(t, filepath.Join(storage, inst.DirName(), root.Fullpath, tc.name))
			assertMissingSharingIndex(t, id)
		})
	}

	t.Run("DoNotAdoptAnExistingLocalDirectory", func(t *testing.T) {
		dir, err := vfs.Mkdir(fs, "/Local child", nil)
		require.NoError(t, err)
		require.NoError(t, s.ApplyBulkFiles(inst, newBatch(dir.ID(), "Incoming child")))

		stored, err := fs.DirByID(dir.ID())
		require.NoError(t, err)
		require.Equal(t, dir.Rev(), stored.Rev())
		require.Equal(t, dir.Fullpath, stored.Fullpath)
		assertMissingSharingIndex(t, dir.ID())
	})

	// The parent is already resolved at the storage boundary: fail just the
	// directory write, not the earlier reads in ApplyBulkFiles.
	newDirectoryWrite := func(t *testing.T, name string) (vfs.VFS, *vfs.DirDoc) {
		t.Helper()
		id := uuidv7()
		ref := &SharedRef{SID: consts.Files + "/" + id, Infos: map[string]SharedInfo{s.SID: {Rule: 0}}}
		_, indexer, err := extractNameAndIndexer(inst, newBatch(id, name)[0], ref)
		require.NoError(t, err)
		dir, err := vfs.NewDirDocWithParent(name, root, nil)
		require.NoError(t, err)
		dir.SetID(id)
		return fs.UseSharingIndexer(indexer), dir
	}

	t.Run("FilesBulkDialFailureRollsBackAndAllowsRetry", func(t *testing.T) {
		shareFS, dir := newDirectoryWrite(t, "Bulk dial failure")
		original := cfg.CouchDB.Client
		transport := &http.Transport{DialContext: func(_ context.Context, network, _ string) (net.Conn, error) {
			return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
		}}
		t.Cleanup(transport.CloseIdleConnections)
		client := *original
		client.Transport = transport
		cfg.CouchDB.Client = &client
		defer func() { cfg.CouchDB.Client = original }()
		err := shareFS.CreateDir(dir)
		cfg.CouchDB.Client = original
		assertUnavailable(t, err, syscall.ECONNREFUSED)
		_, err = fs.DirByID(dir.ID())
		require.ErrorIs(t, err, os.ErrNotExist)
		disk := filepath.Join(storage, inst.DirName(), dir.Fullpath)
		require.NoDirExists(t, disk)
		assertMissingSharingIndex(t, dir.ID())
		require.NoError(t, shareFS.CreateDir(dir))
		require.DirExists(t, disk)
		stored, err := fs.DirByID(dir.ID())
		require.NoError(t, err)
		require.Equal(t, dir.Rev(), stored.Rev())
	})

	t.Run("FilesBulkMissingDatabaseRollsBack", func(t *testing.T) {
		shareFS, dir := newDirectoryWrite(t, "Bulk database missing")
		require.NoError(t, couchdb.DeleteDB(inst, consts.Files))
		err := shareFS.CreateDir(dir)
		var couchErr *couchdb.Error
		require.ErrorAs(t, err, &couchErr)
		require.Equal(t, http.StatusNotFound, couchErr.StatusCode)
		require.True(t, couchdb.IsNoDatabaseError(err))
		require.NoDirExists(t, filepath.Join(storage, inst.DirName(), dir.Fullpath))
		assertMissingSharingIndex(t, dir.ID())
	})
}
