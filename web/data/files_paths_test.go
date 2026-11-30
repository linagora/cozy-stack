package data

import (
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

func TestPublicLinkFilePaths(t *testing.T) {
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

	album := getDocForTest("io.cozy.events", inst)
	docs, err := vfs.MkdirAll(inst.VFS(), "/Private/Docs")
	require.NoError(t, err)
	old := docs.Clone().(*vfs.DirDoc)
	docs.AddReferencedBy(couchdb.DocReference{Type: album.DocType(), ID: album.ID()})
	require.NoError(t, inst.VFS().UpdateDirDoc(old, docs))

	rules := permission.Set{
		{Type: consts.Files, Verbs: permission.Verbs(permission.GET), Values: []string{docs.DocID}},
		{Type: album.DocType(), Verbs: permission.Verbs(permission.GET), Values: []string{album.ID()}},
	}
	link, err := inst.MakeJWT(consts.ShareAudience, "email", "io.cozy.files", "", time.Now())
	require.NoError(t, err)
	_, err = permission.CreateShareSet(inst, &permission.Permission{Type: "app", Permissions: rules},
		"", map[string]string{"email": link}, nil, permission.Permission{Permissions: rules}, nil, false)
	require.NoError(t, err)

	get := func(url, token, query, value string) *httpexpect.Response {
		return testutils.CreateTestClient(t, ts.URL).GET(url).WithQuery(query, value).
			WithHeader("Authorization", "Bearer "+token).Expect().Status(200)
	}
	file := "/data/" + consts.Files + "/" + docs.DocID

	get(file, link, "revs", "false").JSON().Object().HasValue("path", "/Docs").HasValue("_id", docs.DocID)
	obj := get(file, link, "revs", "true").JSON().Object()
	obj.HasValue("path", "/Docs").ContainsKey("_revisions")
	get(file, token, "revs", "false").JSON().Object().HasValue("path", "/Private/Docs")
	get(file, token, "revs", "true").JSON().Object().HasValue("path", "/Private/Docs")

	res := get("/data/"+album.DocType()+"/"+album.ID()+"/relationships/references", link, "include", "files")
	assert.NotContains(t, res.Body().Raw(), "Private")
	res.JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object().Path("$.included[0].attributes.path").String().IsEqual("/Docs")
}
