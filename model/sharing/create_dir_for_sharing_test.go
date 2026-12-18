package sharing

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

type sharingCreateTransport func(*http.Request) (*http.Response, error)

func (transport sharingCreateTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

func TestCreateDirForSharingRetriesNameCollisionsOnly(t *testing.T) {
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
	disk := func(name string) string { return filepath.Join(storage, inst.Domain, name) }

	for _, tc := range []struct {
		title          string
		commit         bool
		opaqueConflict bool
	}{
		{title: "Response lost after commit", commit: true},
		{title: "No response and no commit"},
		{title: "Unrecognized conflict after commit", commit: true, opaqueConflict: true},
	} {
		t.Run(tc.title, func(t *testing.T) {
			rule := Rule{Title: tc.title, DocType: consts.Files, Values: []string{uuidv7()}}
			sharing := &Sharing{SID: uuidv7()}
			original := cfg.CouchDB.Client
			transport := original.Transport
			if transport == nil {
				transport = http.DefaultTransport
			}
			endpoint := "/" + url.PathEscape(couchdb.EscapeCouchdbName(inst.DBPrefix()+"/"+consts.Files)) + "/" + rule.Values[0]
			client := *original
			lost := errors.New("test: no create response")
			attempts := 0
			client.Transport = sharingCreateTransport(func(req *http.Request) (*http.Response, error) {
				if req.Method != http.MethodPut || req.URL.EscapedPath() != endpoint {
					return transport.RoundTrip(req)
				}
				attempts++
				if tc.commit {
					resp, err := transport.RoundTrip(req)
					if err != nil || resp.StatusCode != http.StatusCreated {
						return resp, err
					}
					_ = resp.Body.Close()
					if tc.opaqueConflict {
						resp.StatusCode = http.StatusConflict
						resp.Body = io.NopCloser(strings.NewReader("unrecognized conflict"))
						return resp, nil
					}
				}
				return nil, lost
			})
			cfg.CouchDB.Client = &client
			t.Cleanup(func() { cfg.CouchDB.Client = original })
			dir, err := sharing.CreateDirForSharing(inst, &rule, consts.RootDirID)
			cfg.CouchDB.Client = original

			require.Nil(t, dir)
			couchErr, ok := couchdb.IsCouchError(err)
			require.True(t, ok, "%v", err)
			if tc.opaqueConflict {
				require.Equal(t, http.StatusConflict, couchErr.StatusCode)
				require.Equal(t, "wrong_json", couchErr.Name)
			} else {
				require.ErrorIs(t, couchErr.Original, lost)
			}
			require.Equal(t, 1, attempts, "do not retry the create or update an unconfirmed directory")
			indexed, err := fs.DirByID(rule.Values[0])
			if tc.commit {
				require.NoError(t, err)
				require.Equal(t, tc.title, indexed.DocName)
			} else {
				require.ErrorIs(t, err, os.ErrNotExist)
			}
			require.DirExists(t, disk(tc.title))
			_, err = os.Stat(disk(tc.title + " (2)"))
			require.ErrorIs(t, err, os.ErrNotExist)
			_, err = fs.DirByPath("/" + tc.title + " (2)")
			require.ErrorIs(t, err, os.ErrNotExist)
		})
	}

	t.Run("FileWithSameIDDoesNotCauseAnotherAttempt", func(t *testing.T) {
		const title = "ID belongs to a file"
		id := uuidv7()
		file := &vfs.FileDoc{Type: "file", DocID: id, DocName: "Original file", DirID: consts.RootDirID}
		require.NoError(t, couchdb.CreateNamedDoc(inst, file))
		sharing := &Sharing{SID: uuidv7()}
		rule := Rule{Title: title, DocType: consts.Files, Values: []string{id}}

		dir, err := sharing.CreateDirForSharing(inst, &rule, consts.RootDirID)
		require.Nil(t, dir)
		couchErr, ok := couchdb.IsCouchError(err)
		require.True(t, ok, "%v", err)
		require.Equal(t, http.StatusConflict, couchErr.StatusCode)
		require.Equal(t, "conflict", couchErr.Name)
		unchanged, err := fs.FileByID(id)
		require.NoError(t, err)
		require.Equal(t, file.Rev(), unchanged.Rev())
		for _, name := range []string{title, title + " (2)"} {
			_, err = os.Stat(disk(name))
			require.ErrorIs(t, err, os.ErrNotExist)
			_, err = fs.DirByPath("/" + name)
			require.ErrorIs(t, err, os.ErrNotExist)
		}
	})

	t.Run("ExistingLocalNameGetsSuffix", func(t *testing.T) {
		const title = "Occupied name"
		local, err := vfs.NewDirDocWithPath(title, consts.RootDirID, "/", nil)
		require.NoError(t, err)
		require.NoError(t, fs.CreateDir(local))
		rule := Rule{Title: title, DocType: consts.Files, Values: []string{uuidv7()}}
		sharing := &Sharing{SID: uuidv7()}
		dir, err := sharing.CreateDirForSharing(inst, &rule, consts.RootDirID)
		require.NoError(t, err)
		require.Equal(t, title+" (2)", dir.DocName)
		indexed, err := fs.DirByID(rule.Values[0])
		require.NoError(t, err)
		require.Equal(t, dir.Fullpath, indexed.Fullpath)
		require.DirExists(t, disk(dir.DocName))
		unchanged, err := fs.DirByPath("/" + title)
		require.NoError(t, err)
		require.Equal(t, local.ID(), unchanged.ID())
		require.Equal(t, local.Rev(), unchanged.Rev())
		require.DirExists(t, disk(title))
	})
}
