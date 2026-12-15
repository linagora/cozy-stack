package files_test

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/jsonapi"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/cozy/cozy-stack/web/data"
	"github.com/cozy/cozy-stack/web/errors"
	"github.com/cozy/cozy-stack/web/files"
	"github.com/gavv/httpexpect/v2"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

func TestRemoveDriveRootReferences(t *testing.T) {
	env := setupReferenceRemoval(t)
	for _, tc := range []struct {
		name              string
		file, provisioned bool
	}{
		{name: "DirectoryRoot"},
		{name: "SingleFileRoot", file: true},
		{name: "InactiveProvisionedRoot", provisioned: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref := couchdb.DocReference{Type: consts.Sharings, ID: tc.name}
			album := couchdb.DocReference{Type: consts.PhotosAlbums, ID: ref.ID}
			root := env.createTarget(t, tc.name+"-root", tc.file, ref, album)
			other := env.createTarget(t, tc.name+"-other", false, ref)
			s := &sharing.Sharing{
				SID: ref.ID, Owner: true, Active: !tc.provisioned, Drive: true,
				Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{root.ID}}},
			}
			if tc.file {
				s.DriveRootType = sharing.DriveRootTypeFile
			}
			wantErr := sharing.ErrDriveRootReference
			if tc.provisioned {
				s.Reference = &sharing.Reference{Source: "test", ID: ref.ID}
				wantErr = sharing.ErrProvisionedDrive
			}
			require.NoError(t, couchdb.CreateNamedDocWithDB(env.inst, s))

			// Neither route writes an allowed removal earlier in the list.
			env.removeReferencedBy(t, root.ID, album, ref).Status(http.StatusForbidden).
				JSON(httpexpect.ContentOpts{MediaType: jsonapi.ContentType}).Path("$.errors[0].detail").Equal(wantErr.Error())
			env.checkReferences(t, root.ID, ref, album)
			env.removeReferences(t, consts.Sharings, ref.ID, other, root).Status(http.StatusForbidden).
				JSON().Path("$.error").Equal("Forbidden(403): " + wantErr.Error())
			env.checkReferences(t, root.ID, ref, album)
			env.checkReferences(t, other.ID, ref)

			// The same ID under a different type, and the same sharing reference
			// on another directory, are both removable.
			env.removeReferencedBy(t, root.ID, album).Status(http.StatusOK)
			env.checkReferences(t, root.ID, ref)
			env.removeReferences(t, consts.Sharings, ref.ID, other).Status(http.StatusNoContent)
			env.checkReferences(t, other.ID)
			if !tc.provisioned {
				require.NoError(t, s.RemoveReferenceForSharing(env.inst, s.FirstFilesRule()))
				env.checkReferences(t, root.ID)
			}
		})
	}

	t.Run("NonRootFileWithProvisionedReference", func(t *testing.T) {
		ref := couchdb.DocReference{Type: consts.Sharings, ID: "provisioned-file"}
		root := env.createTarget(t, "provisioned-root", false, ref)
		file := env.createTarget(t, "non-root", true, ref)
		s := &sharing.Sharing{
			SID: ref.ID, Owner: true, Active: true, Drive: true,
			Reference: &sharing.Reference{Source: "test", ID: ref.ID},
			Rules:     []sharing.Rule{{DocType: consts.Files, Values: []string{root.ID}}},
		}
		require.NoError(t, couchdb.CreateNamedDocWithDB(env.inst, s))

		env.removeReferencedBy(t, file.ID, ref).Status(http.StatusForbidden)
		env.checkReferences(t, file.ID, ref)
		env.removeReferences(t, ref.Type, ref.ID, file).Status(http.StatusForbidden)
		env.checkReferences(t, file.ID, ref)
	})
}

func TestRemoveUnprotectedDriveReferences(t *testing.T) {
	env := setupReferenceRemoval(t)
	for _, tc := range []struct {
		name                 string
		owner, active, drive bool
		missing, absent      bool
	}{
		{name: "Inactive", owner: true, drive: true},
		{name: "Recipient", active: true, drive: true},
		{name: "Classic", owner: true, active: true},
		{name: "MissingSharing", missing: true},
		{name: "AbsentReference", owner: true, active: true, drive: true, absent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref := couchdb.DocReference{Type: consts.Sharings, ID: tc.name}
			album := couchdb.DocReference{Type: consts.PhotosAlbums, ID: "keep"}
			refs := []couchdb.DocReference{album}
			if !tc.absent {
				refs = append(refs, ref)
			}
			file := env.createTarget(t, tc.name+"-file", true, refs...)
			if !tc.missing {
				s := &sharing.Sharing{SID: ref.ID, Owner: tc.owner, Active: tc.active, Drive: tc.drive}
				if tc.absent {
					// The unrelated file does not carry this provisioned sharing's reference.
					root := env.createTarget(t, tc.name+"-root", false, ref)
					s.Reference = &sharing.Reference{Source: "test", ID: tc.name}
					s.Rules = []sharing.Rule{{DocType: consts.Files, Values: []string{root.ID}}}
				} else {
					s.DriveRootType = sharing.DriveRootTypeFile
					s.Rules = []sharing.Rule{{DocType: consts.Files, Values: []string{file.ID}}}
				}
				require.NoError(t, couchdb.CreateNamedDocWithDB(env.inst, s))
			}

			env.removeReferencedBy(t, file.ID, ref).Status(http.StatusOK)
			env.checkReferences(t, file.ID, album)
			if !tc.absent {
				doc, err := env.inst.VFS().FileByID(file.ID)
				require.NoError(t, err)
				doc.AddReferencedBy(ref)
				require.NoError(t, couchdb.UpdateDoc(env.inst, doc))
			}
			env.removeReferences(t, consts.Sharings, ref.ID, file).Status(http.StatusNoContent)
			env.checkReferences(t, file.ID, album)
		})
	}
}

type referenceRemovalEnv struct {
	inst  *instance.Instance
	url   string
	token string
}

func setupReferenceRemoval(t *testing.T) referenceRemovalEnv {
	t.Helper()
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	config.GetConfig().Fs.URL = &url.URL{Scheme: "file", Host: "localhost", Path: t.TempDir()}
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	_, token := setup.GetTestClient(consts.Files)
	ts := setup.GetTestServerMultipleRoutes(map[string]func(*echo.Group){
		"/files": files.Routes,
		"/data":  data.Routes,
	}, func(e *echo.Echo) *echo.Echo {
		e.HTTPErrorHandler = errors.ErrorHandler
		return e
	})
	return referenceRemovalEnv{inst: inst, url: ts.URL, token: token}
}

func (env referenceRemovalEnv) createTarget(t *testing.T, name string, file bool, refs ...couchdb.DocReference) couchdb.DocReference {
	t.Helper()
	fs := env.inst.VFS()
	if file {
		doc, err := vfs.NewFileDoc(name+".txt", consts.RootDirID, 0, nil, "text/plain", "text", time.Now(), false, false, false, nil)
		require.NoError(t, err)
		doc.SetID(name)
		doc.ReferencedBy = refs
		require.NoError(t, fs.CreateNamedFileDoc(doc))
		return couchdb.DocReference{Type: consts.Files, ID: doc.ID()}
	}
	dir, err := vfs.NewDirDoc(fs, name, consts.RootDirID, nil)
	require.NoError(t, err)
	dir.ReferencedBy = refs
	require.NoError(t, fs.CreateDir(dir))
	return couchdb.DocReference{Type: consts.Files, ID: dir.ID()}
}

func (env referenceRemovalEnv) removeReferencedBy(t *testing.T, fileID string, refs ...couchdb.DocReference) *httpexpect.Response {
	t.Helper()
	return env.remove(t, "/files/"+fileID+"/relationships/referenced_by", refs)
}

func (env referenceRemovalEnv) removeReferences(t *testing.T, doctype, routeID string, targets ...couchdb.DocReference) *httpexpect.Response {
	t.Helper()
	return env.remove(t, "/data/"+doctype+"/"+routeID+"/relationships/references", targets)
}

func (env referenceRemovalEnv) remove(t *testing.T, path string, refs []couchdb.DocReference) *httpexpect.Response {
	t.Helper()
	return testutils.CreateTestClient(t, env.url).DELETE(path).
		WithHeader("Authorization", "Bearer "+env.token).
		WithJSON(map[string][]couchdb.DocReference{"data": refs}).Expect()
}

func (env referenceRemovalEnv) checkReferences(t *testing.T, docID string, refs ...couchdb.DocReference) {
	t.Helper()
	dir, file, err := env.inst.VFS().DirOrFileByID(docID)
	require.NoError(t, err)
	if dir != nil {
		require.ElementsMatch(t, refs, dir.ReferencedBy)
	} else {
		require.ElementsMatch(t, refs, file.ReferencedBy)
	}
}
