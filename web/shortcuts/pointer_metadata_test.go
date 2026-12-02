package shortcuts

import (
	"testing"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/gavv/httpexpect/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAShortcutIsNotAPointer(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	_, token := setup.GetTestClient(consts.Files)
	ts := setup.GetTestServer("/shortcuts", Routes)
	t.Cleanup(ts.Close)

	id := testutils.CreateTestClient(t, ts.URL).POST("/shortcuts").
		WithHeader("Content-Type", "application/vnd.api+json").
		WithHeader("Authorization", "Bearer "+token).
		WithBytes([]byte(`{"data":{"type":"io.cozy.files.shortcuts","attributes":{"name":"forged.url","url":"` + targetURL + `","metadata":{"externalId":"someone-elses","other":"kept"}}}}`)).
		Expect().Status(201).JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).Object().Path("$.data.id").String().NotEmpty().Raw()

	f, err := inst.VFS().FileByID(id)
	require.NoError(t, err)
	assert.NotContains(t, f.Metadata, vfs.MetadataExternalID)
	assert.Equal(t, "kept", f.Metadata["other"])
}
