package vfsafero_test

import (
	"encoding/json"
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
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/model/vfs/vfsafero"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/couchdb/revision"
	"github.com/cozy/cozy-stack/pkg/lock"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

const docsMime = "application/vnd.twake.docs"

func TestCreateEmptyPersonalPointer(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	config.GetConfig().Lock = lock.NewInMemory()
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
	instanceURL := inst.PageURL("/", nil)
	identity := vfs.Pointer{ExternalID: "docs-id", Role: "owner", AsOf: time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)}
	create := func(name string) (*vfs.FileDoc, error) {
		return vfsafero.CreateEmptyPersonalPointerForTest(fs, instanceURL, "docs", docsMime, dir, binding.Rev(), name, identity, false, false)
	}
	physicalDir := filepath.Join(root, inst.DirName(), dir.Fullpath)

	t.Run("missing-origin", func(t *testing.T) {
		const name = "Missing origin"
		doc, err := vfsafero.CreateEmptyPersonalPointerForTest(fs, "", "docs", docsMime, dir, binding.Rev(), name, identity, false, false)
		require.ErrorContains(t, err, "pointer destination no longer matches the binding")
		require.Nil(t, doc)
		exists, err := fs.DirChildExists(dir.ID(), name)
		require.NoError(t, err)
		require.False(t, exists)
		_, err = os.Lstat(filepath.Join(physicalDir, name))
		require.ErrorIs(t, err, os.ErrNotExist)
	})

	t.Run("first-revision-and-object", func(t *testing.T) {
		doc, err := create("Budget")
		require.NoError(t, err)
		require.Equal(t, 1, revision.Generation(doc.Rev()))
		var first vfs.FileDoc
		require.NoError(t, couchdb.GetDocRev(inst, consts.Files, doc.ID(), doc.Rev(), &first))
		require.Equal(t, dir.ID(), first.DirID)
		require.Equal(t, "Budget", first.Name())
		require.Equal(t, docsMime, first.Mime)
		require.Equal(t, &identity, first.Pointer)
		require.NotNil(t, first.CozyMetadata)
		require.Equal(t, "docs", first.CozyMetadata.CreatedByApp)
		opener := sharing.FileOpener{Inst: inst, File: &first, Sharing: &sharing.Sharing{Owner: true, Active: true}}
		require.True(t, opener.ShouldOpenLocally(), "a pointer created here must stay local in a classic sharing")
		require.Equal(t, instanceURL, first.CozyMetadata.CreatedOn)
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
		doc, err := vfsafero.CreateEmptyPersonalPointerForTest(fs, instanceURL, "docs", docsMime, dir, binding.Rev(), name, lostIdentity, true, true)
		fault.Store(nil)
		require.ErrorContains(t, err, "uncertain pointer creation")
		require.ErrorContains(t, err, "test: lost Files response")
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
		require.Equal(t, os.ErrExist, err)
		require.Nil(t, doc)
		data, err := os.ReadFile(physical)
		require.NoError(t, err)
		require.Equal(t, "keep", string(data))
		_, err = fs.FileByPath(dir.Fullpath + "/Already there")
		require.ErrorIs(t, err, os.ErrNotExist)
	})

	t.Run("app-specific-first-revision-and-stale-folder", func(t *testing.T) {
		const gristMime = "application/vnd.twake.grist"
		manifest := &couchdb.JSONDoc{Type: consts.Apps, M: map[string]interface{}{
			"_id": consts.Apps + "/grist", "slug": "grist", "state": "ready", "magic_folder": "Grist",
		}}
		require.NoError(t, couchdb.CreateNamedDocWithDB(inst, manifest))
		gristDir, err := pointer.EnsureFolder(inst, "grist")
		require.NoError(t, err)
		require.NotNil(t, gristDir)
		var gristBinding couchdb.JSONDoc
		require.NoError(t, couchdb.GetDoc(inst, consts.PointerFolders, "grist", &gristBinding))
		require.NotEqual(t, dir.ID(), gristDir.ID())

		gristIdentity := identity
		gristIdentity.ExternalID = "grist-id"
		gristIdentity.AsOf = gristIdentity.AsOf.In(time.FixedZone("fixture", 2*60*60))
		doc, err := vfsafero.CreateEmptyPersonalPointerForTest(fs, instanceURL, "grist", gristMime, gristDir, gristBinding.Rev(), "Table", gristIdentity, false, false)
		require.NoError(t, err)
		require.Equal(t, 1, revision.Generation(doc.Rev()))
		var first vfs.FileDoc
		require.NoError(t, couchdb.GetDocRev(inst, consts.Files, doc.ID(), doc.Rev(), &first))
		require.Equal(t, gristDir.ID(), first.DirID)
		require.Equal(t, gristMime, first.Mime)
		require.NotNil(t, first.Pointer)
		require.Equal(t, gristIdentity.ExternalID, first.Pointer.ExternalID)
		require.True(t, gristIdentity.AsOf.Equal(first.Pointer.AsOf))
		_, offset := first.Pointer.AsOf.Zone()
		require.Equal(t, 2*60*60, offset)
		require.NotNil(t, first.CozyMetadata)
		require.Equal(t, "grist", first.CozyMetadata.CreatedByApp)
		data, err := os.ReadFile(filepath.Join(root, inst.DirName(), gristDir.Fullpath, "Table"))
		require.NoError(t, err)
		require.Empty(t, data)
		_, err = fs.FileByPath(dir.Fullpath + "/Table")
		require.ErrorIs(t, err, os.ErrNotExist)

		current, err := fs.DirByID(gristDir.ID())
		require.NoError(t, err)
		current.UpdatedAt = current.UpdatedAt.Add(time.Second)
		require.NoError(t, couchdb.UpdateDoc(inst, current))
		require.NotEqual(t, gristDir.Rev(), current.Rev())
		result, err := vfsafero.CreateEmptyPersonalPointerForTest(fs, instanceURL, "grist", gristMime, gristDir, gristBinding.Rev(), "Stale table", gristIdentity, false, false)
		require.ErrorContains(t, err, "pointer destination no longer matches the binding")
		require.Nil(t, result)
		result, err = vfsafero.CreateEmptyPersonalPointerForTest(fs, instanceURL, "unbound", gristMime, current, gristBinding.Rev(), "Unbound table", gristIdentity, false, false)
		require.True(t, couchdb.IsNotFoundError(err), "%v", err)
		require.Nil(t, result)
		for _, folder := range []*vfs.DirDoc{dir, gristDir} {
			for _, name := range []string{"Stale table", "Unbound table"} {
				_, err = fs.FileByPath(folder.Fullpath + "/" + name)
				require.ErrorIs(t, err, os.ErrNotExist)
				_, err = os.Lstat(filepath.Join(root, inst.DirName(), folder.Fullpath, name))
				require.ErrorIs(t, err, os.ErrNotExist)
			}
		}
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
			doc, err := vfsafero.CreateEmptyPersonalPointerForTest(fs, instanceURL, "docs", docsMime, attempt.dir, attempt.rev, attempt.name, identity, false, false)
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
		physical := filepath.Join(root, inst.DirName(), other.Fullpath)
		for _, tc := range []struct {
			name string
			date time.Time
		}{
			{"Offset in seconds", identity.AsOf.In(time.FixedZone("seconds", 30))},
			{"Invalid UTC year", time.Date(0, 1, 1, 0, 30, 0, 0, time.FixedZone("hour", 60*60))},
			{"Invalid date", time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)},
		} {
			invalidDate := identity
			invalidDate.AsOf = tc.date
			doc, err := vfsafero.CreateEmptyPersonalPointerForTest(fs, instanceURL, "docs", docsMime, other, binding.Rev(), tc.name, invalidDate, false, false)
			require.ErrorContains(t, err, "invalid initial pointer timestamp")
			require.Nil(t, doc)
			_, err = fs.FileByPath(other.Fullpath + "/" + tc.name)
			require.ErrorIs(t, err, os.ErrNotExist)
			_, err = os.Lstat(filepath.Join(physical, tc.name))
			require.ErrorIs(t, err, os.ErrNotExist)
		}
		other.Fullpath += "/."
		require.NoError(t, couchdb.UpdateDoc(inst, other))
		_, err = vfsafero.CreateEmptyPersonalPointerForTest(fs, instanceURL, "docs", docsMime, other, binding.Rev(), "Invalid directory", identity, false, false)
		require.Error(t, err)
		entries, err := os.ReadDir(physical)
		require.NoError(t, err)
		require.Empty(t, entries)
		exists, err := fs.DirChildExists(other.ID(), "Invalid directory")
		require.NoError(t, err)
		require.False(t, exists)
	})
}

func TestCreateEmptyPersonalPointerAfterRejectedPut(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	config.GetConfig().Lock = lock.NewInMemory()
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
	fs := inst.VFS()
	physicalDir := filepath.Join(root, inst.DirName(), dir.Fullpath)
	identity := vfs.Pointer{ExternalID: "docs-id-rejected", Role: "owner", AsOf: time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)}
	instanceURL := inst.PageURL("/", nil)
	create := func(name string, exclusiveStorage, directCouchDB bool) (*vfs.FileDoc, error) {
		return vfsafero.CreateEmptyPersonalPointerForTest(fs, instanceURL, "docs", docsMime, dir, binding.Rev(), name, identity, exclusiveStorage, directCouchDB)
	}

	// A real CouchDB validator rejects the original PUT over an unwrapped transport.
	cluster := config.CouchCluster(inst.DBCluster())
	dbName := url.PathEscape(couchdb.EscapeCouchdbName(inst.DBPrefix() + "/" + consts.Files))
	designURL := cluster.URL.String() + dbName + "/_design/pointer-test-rejection"
	updateDesign := func(method, address, body string) *http.Response {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, address, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		if cluster.Auth != nil {
			password, _ := cluster.Auth.Password()
			req.SetBasicAuth(cluster.Auth.Username(), password)
		}
		res, err := config.CouchClient().Do(req)
		require.NoError(t, err)
		return res
	}
	res := updateDesign(http.MethodPut, designURL, `{"validate_doc_update":"function(doc) { if (doc.type === 'file' && doc.name.indexOf('Rejected pointer') === 0) throw({forbidden: 'fixture pointer rejected'}); }"}`)
	var design couchdb.UpdateResponse
	require.Equal(t, http.StatusCreated, res.StatusCode)
	require.NoError(t, json.NewDecoder(res.Body).Decode(&design))
	require.NoError(t, res.Body.Close())
	require.NotEmpty(t, design.Rev)

	const reusableName = "Rejected pointer reusable"
	for _, tc := range []struct {
		name                          string
		exclusiveStorage, directCouch bool
		kept, uncertain               bool
	}{
		{reusableName, true, true, false, false},
		{"Rejected pointer no storage assurance", false, true, true, false},
		{"Rejected pointer no route assurance", true, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := create(tc.name, tc.exclusiveStorage, tc.directCouch)
			require.Nil(t, doc)
			var rejected *couchdb.Error
			require.ErrorAs(t, err, &rejected)
			require.Equal(t, http.StatusForbidden, rejected.StatusCode)
			require.ErrorContains(t, err, "fixture pointer rejected")
			if tc.uncertain {
				require.ErrorContains(t, err, "uncertain pointer creation")
			} else {
				require.NotContains(t, err.Error(), "uncertain")
			}
			physical := filepath.Join(physicalDir, tc.name)
			if tc.kept {
				data, readErr := os.ReadFile(physical)
				require.NoError(t, readErr)
				require.Empty(t, data)
				if !tc.uncertain {
					require.ErrorContains(t, err, "was not published but storage cleanup failed")
				}
			} else {
				_, statErr := os.Lstat(physical)
				require.ErrorIs(t, statErr, os.ErrNotExist)
			}
			_, err = fs.FileByPath(dir.Fullpath + "/" + tc.name)
			require.ErrorIs(t, err, os.ErrNotExist)
			var all []vfs.FileDoc
			require.NoError(t, couchdb.GetAllDocs(inst, consts.Files, nil, &all))
			for _, d := range all {
				require.NotEqual(t, consts.FileType, d.Type)
			}
		})
	}

	res = updateDesign(http.MethodDelete, designURL+"?rev="+url.QueryEscape(design.Rev), "")
	require.Equal(t, http.StatusOK, res.StatusCode)
	require.NoError(t, res.Body.Close())
	doc, err := create(reusableName, true, true)
	require.NoError(t, err)
	stored, err := fs.FileByPath(dir.Fullpath + "/" + reusableName)
	require.NoError(t, err)
	require.Equal(t, doc.ID(), stored.ID())
	require.Equal(t, 1, revision.Generation(stored.Rev()))
	require.Equal(t, &identity, stored.Pointer)
	data, err := os.ReadFile(filepath.Join(physicalDir, reusableName))
	require.NoError(t, err)
	require.Empty(t, data)
	entries, err := os.ReadDir(physicalDir)
	require.NoError(t, err)
	require.Len(t, entries, 3)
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
