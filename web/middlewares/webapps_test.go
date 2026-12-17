package middlewares

import (
	"net/http/httptest"
	"testing"

	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetWebappIsReadOncePerRequest(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	other := testutils.NewSetup(t, t.Name()+"other").GetTestInstance()

	doc := &couchdb.JSONDoc{Type: consts.Apps, M: map[string]interface{}{
		"_id":   consts.Apps + "/memo",
		"slug":  "memo",
		"state": "ready",
	}}
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, doc))

	c := echo.New().NewContext(httptest.NewRequest("GET", "/", nil), httptest.NewRecorder())
	first, err := GetWebapp(c, inst, "memo")
	require.NoError(t, err)
	require.NoError(t, couchdb.DeleteDoc(inst, doc))

	again, err := GetWebapp(c, inst, "memo")
	require.NoError(t, err)
	assert.Same(t, first, again, "the request keeps the manifest it read")

	// The memo is emptied before the token is parsed, even an invalid one
	_, _ = ParseJWT(c, inst, "not-a-token")
	_, err = GetWebapp(c, inst, "memo")
	assert.Error(t, err, "a new token reads the manifests again")

	_, err = GetWebapp(c, other, "memo")
	assert.Error(t, err, "another instance has its own manifests")

	fresh := echo.New().NewContext(httptest.NewRequest("GET", "/", nil), httptest.NewRecorder())
	_, err = GetWebapp(fresh, inst, "memo")
	assert.Error(t, err, "another request reads the manifest again")

	_, err = GetWebapp(nil, inst, "memo")
	assert.Error(t, err, "no context, no memo")
}
