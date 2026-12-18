package vfs_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/jsonapi"
	"github.com/cozy/cozy-stack/tests/testutils"
	weberrors "github.com/cozy/cozy-stack/web/errors"
	"github.com/cozy/cozy-stack/web/files"
	"github.com/labstack/echo/v4"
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

	t.Run("DialFailureAllowsRetry", func(t *testing.T) {
		doc := newDir(t, "Not sent", "not-sent-directory")
		original := cfg.CouchDB.Client
		transport := &http.Transport{
			DialContext: func(_ context.Context, network, _ string) (net.Conn, error) {
				return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
			},
		}
		t.Cleanup(transport.CloseIdleConnections)
		client := *original
		client.Transport = transport
		cfg.CouchDB.Client = &client
		t.Cleanup(func() { cfg.CouchDB.Client = original })
		err := fs.CreateDir(doc)
		cfg.CouchDB.Client = original

		couchErr, ok := couchdb.IsCouchError(err)
		require.True(t, ok)
		require.ErrorIs(t, couchErr.Original, syscall.ECONNREFUSED)
		_, err = fs.DirByID(doc.ID())
		require.ErrorIs(t, err, os.ErrNotExist)
		_, err = os.Stat(diskPath(doc.Fullpath))
		require.ErrorIs(t, err, os.ErrNotExist, "a create that never connected leaves no directory")
		require.NoError(t, fs.CreateDir(doc))
		indexed, err := fs.DirByPath(doc.Fullpath)
		require.NoError(t, err)
		require.Equal(t, doc.ID(), indexed.ID())
	})

	t.Run("RedirectAfterCommitIsNotFollowed", func(t *testing.T) {
		doc := newDir(t, "Redirect after commit", "redirected-directory")
		original := cfg.CouchDB.Client
		var followed atomic.Bool
		gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/after-commit" {
				followed.Store(true)
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, `{"error":"conflict","reason":"Document update conflict."}`)
				return
			}
			upstream := req.Clone(req.Context())
			upstream.RequestURI = ""
			upstream.URL.Scheme = "http"
			upstream.URL.Host = req.Host
			resp, err := original.Do(upstream)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusCreated {
				http.Error(w, resp.Status, http.StatusBadGateway)
				return
			}
			http.Redirect(w, req, "/after-commit", http.StatusTemporaryRedirect)
		}))
		t.Cleanup(gateway.Close)

		dialer := net.Dialer{}
		transport := &http.Transport{
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, network, gateway.Listener.Addr().String())
			},
		}
		t.Cleanup(transport.CloseIdleConnections)
		client := *original
		client.Transport = transport
		cfg.CouchDB.Client = &client
		t.Cleanup(func() { cfg.CouchDB.Client = original })
		err := fs.CreateDir(doc)
		cfg.CouchDB.Client = original

		couchErr, ok := couchdb.IsCouchError(err)
		require.True(t, ok)
		require.Equal(t, http.StatusTemporaryRedirect, couchErr.StatusCode)
		require.False(t, followed.Load())
		committed, err := fs.DirByID(doc.ID())
		require.NoError(t, err)
		require.NotEmpty(t, committed.Rev())
		require.DirExists(t, diskPath(committed.Fullpath))
	})

	t.Run("TLSVerificationFailureAllowsRetry", func(t *testing.T) {
		doc := newDir(t, "Untrusted TLS", "untrusted-directory")
		var received atomic.Bool
		server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			received.Store(true)
			w.WriteHeader(http.StatusBadGateway)
		}))
		t.Cleanup(server.Close)

		original := cfg.CouchDB
		target, err := url.Parse(server.URL + "/")
		require.NoError(t, err)
		client := &http.Client{Transport: &http.Transport{}}
		t.Cleanup(client.CloseIdleConnections)
		cfg.CouchDB.Client = client
		if cluster := db.DBCluster(); 0 <= cluster && cluster < len(cfg.CouchDB.Clusters) {
			cfg.CouchDB.Clusters = append([]config.CouchDBCluster(nil), original.Clusters...)
			cfg.CouchDB.Clusters[cluster].URL = target
		} else {
			cfg.CouchDB.Global.URL = target
		}
		t.Cleanup(func() { cfg.CouchDB = original })
		err = fs.CreateDir(doc)
		cfg.CouchDB = original

		couchErr, ok := couchdb.IsCouchError(err)
		require.True(t, ok, "%v", err)
		var certErr *tls.CertificateVerificationError
		require.ErrorAs(t, couchErr.Original, &certErr)
		require.False(t, received.Load())
		_, err = fs.DirByID(doc.ID())
		require.ErrorIs(t, err, os.ErrNotExist)
		_, err = os.Stat(diskPath(doc.Fullpath))
		require.ErrorIs(t, err, os.ErrNotExist)
		require.NoError(t, fs.CreateDir(doc))
		indexed, err := fs.DirByID(doc.ID())
		require.NoError(t, err)
		require.Equal(t, doc.Rev(), indexed.Rev())
	})

	t.Run("CouchDBDocumentSizeRejectionAllowsRetry", func(t *testing.T) {
		doc := newDir(t, "Too large", "")
		// Exceed CouchDB's default per-document limit, not the HTTP limit.
		doc.Metadata = vfs.Metadata{"description": strings.Repeat("x", 8_100_000)}
		err := fs.CreateDir(doc)
		couchErr, ok := couchdb.IsCouchError(err)
		require.True(t, ok, "%v", err)
		require.Equal(t, http.StatusRequestEntityTooLarge, couchErr.StatusCode)
		require.Equal(t, "document_too_large", couchErr.Name)
		_, err = fs.DirByPath(doc.Fullpath)
		require.ErrorIs(t, err, os.ErrNotExist)
		_, err = os.Stat(diskPath(doc.Fullpath))
		require.ErrorIs(t, err, os.ErrNotExist)
		doc.Metadata = nil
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

	t.Run("DatabaseSetupRejectionAllowsRetry", func(t *testing.T) {
		// Run last: the test needs a real missing database after VFS setup.
		require.NoError(t, couchdb.DeleteDB(db, consts.Files))
		doc := newDir(t, "Database setup rejected", "")
		cfgURL := config.CouchCluster(db.DBCluster()).URL
		proxy := httputil.NewSingleHostReverseProxy(&url.URL{Scheme: cfgURL.Scheme, Host: cfgURL.Host})
		dbEndpoint := "/" + url.PathEscape(couchdb.EscapeCouchdbName(db.DBPrefix()+"/"+consts.Files)) + "/"
		gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method == http.MethodPut && req.URL.EscapedPath() == dbEndpoint {
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"error":"forbidden","reason":"test: database setup denied"}`)
				return
			}
			proxy.ServeHTTP(w, req)
		}))
		t.Cleanup(gateway.Close)

		original := cfg.CouchDB.Client
		client := *original
		dialer := net.Dialer{}
		client.Transport = &http.Transport{
			DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
				return dialer.DialContext(ctx, network, gateway.Listener.Addr().String())
			},
		}
		t.Cleanup(client.CloseIdleConnections)
		cfg.CouchDB.Client = &client
		t.Cleanup(func() { cfg.CouchDB.Client = original })
		err := fs.CreateDir(doc, vfs.AllowCreationInTrash)
		cfg.CouchDB.Client = original

		couchErr, ok := couchdb.IsCouchError(err)
		require.True(t, ok, "%v", err)
		require.Equal(t, http.StatusForbidden, couchErr.StatusCode)
		require.Equal(t, "test: database setup denied", couchErr.Reason)

		response := httptest.NewRecorder()
		c := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/files?Type=directory", nil), response)
		weberrors.ErrorHandler(files.WrapVfsError(err), c)
		require.Equal(t, http.StatusForbidden, response.Code)
		var body struct{ Errors []jsonapi.Error }
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
		require.Len(t, body.Errors, 1)
		require.Equal(t, "forbidden", body.Errors[0].Title)
		require.Equal(t, "test: database setup denied", body.Errors[0].Detail)

		require.True(t, couchdb.IsNoDatabaseError(couchdb.GetDoc(db, consts.Files, consts.RootDirID, &couchdb.JSONDoc{})))
		_, err = os.Stat(diskPath(doc.Fullpath))
		require.ErrorIs(t, err, os.ErrNotExist)
		require.NoError(t, fs.CreateDir(doc, vfs.AllowCreationInTrash))
		indexed, err := fs.DirByID(doc.ID())
		require.NoError(t, err)
		require.Equal(t, doc.Rev(), indexed.Rev())
		require.DirExists(t, diskPath(doc.Fullpath))
	})
}
