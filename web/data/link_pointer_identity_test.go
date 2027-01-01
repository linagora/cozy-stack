package data

import (
	"net/http"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/gavv/httpexpect/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLinkGetsPointersWithoutTheirIdentity checks the Data API: a public link
// reads a pointer without its external identity.
func TestLinkGetsPointersWithoutTheirIdentity(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	_, token := setup.GetTestClient(consts.Files)
	ts := setup.GetTestServer("/data", Routes)
	t.Cleanup(ts.Close)

	const externalID = "5d7d2c3e-0c4b-4f4e-9a57-3f2f6f1b2a10"
	const legacyID = "legacy-document-7f3a"
	album := getDocForTest("io.cozy.events", inst)
	shared, err := vfs.Mkdir(inst.VFS(), "/Shared", nil)
	require.NoError(t, err)
	doc, err := vfs.NewFileDoc("Plan.docs-note", shared.ID(), 0, nil, "application/vnd.twake.docs", "text", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	doc.SetNewPointer(vfs.Pointer{ExternalID: externalID, Role: "writer"})
	doc.Metadata = vfs.Metadata{"externalId": legacyID}
	doc.AddReferencedBy(couchdb.DocReference{Type: album.DocType(), ID: album.ID()})
	f, err := inst.VFS().CreateFile(doc, nil)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	link := func(name string, rules permission.Set) string {
		code, err := inst.MakeJWT(consts.ShareAudience, name, "io.cozy.files", "", time.Now())
		require.NoError(t, err)
		_, err = permission.CreateShareSet(inst, &permission.Permission{Type: "app", Permissions: rules},
			"", map[string]string{name: code}, nil, permission.Permission{Permissions: rules}, nil, false)
		require.NoError(t, err)
		return code
	}
	folderLink := link("folder", permission.Set{
		{Type: consts.Files, Verbs: permission.Verbs(permission.GET), Values: []string{shared.ID()}},
		{Type: album.DocType(), Verbs: permission.Verbs(permission.GET), Values: []string{album.ID()}},
	})
	fileLink := link("file", permission.Set{{Type: consts.Files, Verbs: permission.Verbs(permission.GET), Values: []string{doc.ID()}}})
	client := func(t *testing.T) *httpexpect.Expect { return testutils.CreateTestClient(t, ts.URL) }
	hidden := func(t *testing.T, body string) {
		t.Helper()
		assert.NotContains(t, body, externalID)
		assert.NotContains(t, body, legacyID)
		assert.Contains(t, body, `"pointer":{"role":"writer"}`)
	}
	file := "/data/" + consts.Files + "/" + doc.ID()

	t.Run("TheOwnerGetsTheIdentity", func(t *testing.T) {
		e := client(t)
		body := e.GET(file).WithHeader("Authorization", "Bearer "+token).Expect().Status(http.StatusOK).Body().Raw()
		assert.Contains(t, body, externalID)
		assert.Contains(t, body, legacyID)
	})

	t.Run("Read", func(t *testing.T) {
		e := client(t)
		for _, revs := range []string{"false", "true"} {
			hidden(t, e.GET(file).WithQuery("revs", revs).WithHeader("Authorization", "Bearer "+fileLink).
				Expect().Status(http.StatusOK).Body().Raw())
		}
	})

	t.Run("References", func(t *testing.T) {
		e := client(t)
		hidden(t, e.GET("/data/"+album.DocType()+"/"+album.ID()+"/relationships/references").
			WithQuery("include", "files").WithHeader("Authorization", "Bearer "+folderLink).
			Expect().Status(http.StatusOK).Body().Raw())
	})
}
