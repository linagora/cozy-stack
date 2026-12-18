package vfs_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

type directoryCreateTransport func(*http.Request) (*http.Response, error)

func (transport directoryCreateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

func TestAferoDirectoryCreate(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	cfg := config.GetConfig()
	storage := t.TempDir()
	prefix := filepath.Base(filepath.Dir(storage)) + ".test.example.org"
	db := &contexter{domain: prefix, prefix: prefix, context: "cozy_beta"}
	const segment = "vfs"
	fs := makeAferoFSAt(t, db, config.Lock().ReadWrite(db, "vfs-afero-test"), storage, segment)
	diskPath := func(name string) string { return filepath.Join(storage, segment, name) }
	newDir := func(t *testing.T, name, id string) *vfs.DirDoc {
		t.Helper()
		dir, err := vfs.NewDirDocWithPath(name, consts.RootDirID, "/", nil)
		require.NoError(t, err)
		dir.SetID(id)
		return dir
	}

	for _, tc := range []struct {
		name        string
		method      string
		id          string
		invalidJSON bool
	}{
		{"NamedResponseLost", http.MethodPut, "named-directory", false},
		{"AnonymousResponseLost", http.MethodPost, "", false},
		{"NamedResponseUnreadable", http.MethodPut, "unreadable-response-directory", true},
	} {
		t.Run(tc.name+"AfterCommit", func(t *testing.T) {
			doc := newDir(t, tc.name, tc.id)
			endpoint := "/" + url.PathEscape(couchdb.EscapeCouchdbName(db.DBPrefix()+"/"+consts.Files)) + "/" + tc.id
			original := cfg.CouchDB.Client
			client := *original
			transport := client.Transport
			if transport == nil {
				transport = http.DefaultTransport
			}
			loss := errors.New("test: lost CouchDB response after commit")
			intercepted := false
			client.Transport = directoryCreateTransport(func(req *http.Request) (*http.Response, error) {
				res, err := transport.RoundTrip(req)
				if intercepted || req.Method != tc.method || req.URL.EscapedPath() != endpoint || err != nil || res.StatusCode != http.StatusCreated {
					return res, err
				}
				intercepted = true
				_ = res.Body.Close()
				if tc.invalidJSON {
					res.Body = io.NopCloser(strings.NewReader("!"))
					return res, nil
				}
				return nil, loss
			})
			cfg.CouchDB.Client = &client
			t.Cleanup(func() { cfg.CouchDB.Client = original })

			err := fs.CreateDir(doc)
			cfg.CouchDB.Client = original
			require.True(t, intercepted, "CouchDB must have acknowledged the selected write")
			if tc.invalidJSON {
				var syntaxErr *json.SyntaxError
				require.ErrorAs(t, err, &syntaxErr)
			} else {
				require.ErrorContains(t, err, loss.Error(), "an unconfirmed create cannot report success")
			}
			committed, err := fs.DirByPath(doc.Fullpath)
			require.NoError(t, err)
			require.NotEmpty(t, committed.ID())
			if tc.id != "" {
				require.Equal(t, tc.id, committed.ID())
			}
			physical := diskPath(doc.Fullpath)
			info, err := os.Stat(physical)
			require.NoError(t, err, "the committed directory still needs its physical path")
			require.True(t, info.IsDir())

			require.ErrorIs(t, fs.CreateDir(doc), os.ErrExist)
			unchanged, err := fs.DirByPath(doc.Fullpath)
			require.NoError(t, err)
			require.Equal(t, committed.ID(), unchanged.ID())
			require.Equal(t, committed.Rev(), unchanged.Rev())

			if tc.id != "" {
				require.NoError(t, os.Remove(physical))
				require.True(t, couchdb.IsConflictError(fs.CreateDir(doc)), "replaying a named create cannot report a missing directory ready")
				_, err = os.Stat(physical)
				require.ErrorIs(t, err, os.ErrNotExist, "do not leave a newly created shell for the indexed entry")
			}
		})
	}

	t.Run("EncodingFailureAllowsCorrectedRetry", func(t *testing.T) {
		doc := newDir(t, "Invalid timestamp", "")
		doc.CreatedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
		var marshalErr *json.MarshalerError
		require.ErrorAs(t, fs.CreateDir(doc), &marshalErr)
		_, err := fs.DirByPath(doc.Fullpath)
		require.ErrorIs(t, err, os.ErrNotExist)
		_, err = os.Stat(diskPath(doc.Fullpath))
		require.ErrorIs(t, err, os.ErrNotExist, "an encoding failure cannot leave a physical path behind")
		doc.CreatedAt = doc.UpdatedAt
		require.NoError(t, fs.CreateDir(doc))
		indexed, err := fs.DirByPath(doc.Fullpath)
		require.NoError(t, err)
		require.Equal(t, doc.ID(), indexed.ID())
	})

	t.Run("ConfirmedRejectionRollsBackNewPathOnly", func(t *testing.T) {
		original := newDir(t, "Original", "existing-directory")
		require.NoError(t, fs.CreateDir(original))
		duplicate := newDir(t, "Duplicate", original.ID())
		require.True(t, couchdb.IsConflictError(fs.CreateDir(duplicate)))
		_, err := os.Stat(diskPath(duplicate.Fullpath))
		require.ErrorIs(t, err, os.ErrNotExist)
		info, err := os.Stat(diskPath(original.Fullpath))
		require.NoError(t, err)
		require.True(t, info.IsDir())
		indexed, err := fs.DirByID(original.ID())
		require.NoError(t, err)
		require.Equal(t, original.Fullpath, indexed.Fullpath)
		require.Equal(t, original.Rev(), indexed.Rev())
	})
}
