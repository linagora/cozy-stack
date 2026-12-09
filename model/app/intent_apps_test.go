package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListIntentApps(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	inst := &instance.Instance{Domain: "intent-apps.example", Prefix: "intent-apps-" + t.Name()}
	require.NoError(t, couchdb.ResetDB(inst, consts.Apps))
	t.Cleanup(func() { _ = couchdb.DeleteDB(inst, consts.Apps) })

	for _, raw := range []string{
		`{"_id": "io.cozy.apps/drive", "slug": "drive", "state": "ready",
		  "permissions": {"files": {"type": "io.cozy.files"}},
		  "intents": [{"action": "PICK", "type": ["io.cozy.files"], "href": "/#/picker"}],
		  "client_url_flag": "drive.client_url"}`,
		`{"_id": "io.cozy.apps/mail", "slug": "mail", "state": "ready", "service_url_flag": "mail.service_url"}`,
		`{"_id": "io.cozy.apps/broken", "slug": "broken", "state": "ready", "service_url_flag": true}`,
		`{"_id": "io.cozy.apps/notes", "slug": "notes", "state": "ready", "client_url_flag": "notes.client_url"}`,
	} {
		doc := couchdb.JSONDoc{}
		require.NoError(t, doc.UnmarshalJSON([]byte(raw)))
		doc.Type = consts.Apps
		require.NoError(t, couchdb.CreateNamedDocWithDB(inst, &doc))
	}

	// mail is served from a directory: its own manifest is listed instead.
	dir := t.TempDir()
	manifest := `{"slug": "mail", "type": "webapp", "version": "1.0.0", "permissions": {},
	  "intents": [{"action": "OPEN", "type": ["io.cozy.mails"]}]}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, WebappManifestName), []byte(manifest), 0o600))
	// notes is given a directory without a manifest: its doc stays listed.
	SetupAppsDir(map[string]string{"mail": dir, "notes": t.TempDir()})
	t.Cleanup(func() { delete(appsdir, "mail"); delete(appsdir, "notes") })

	apps, err := ListIntentApps(inst)
	require.NoError(t, err)
	bySlug := map[string]*WebappManifest{}
	for _, man := range apps {
		require.NotContains(t, bySlug, man.Slug(), "each app is listed once")
		bySlug[man.Slug()] = man
	}
	require.Len(t, bySlug, 3, "the doc that does not decode is left out")
	require.NotNil(t, bySlug["notes"])
	assert.False(t, bySlug["notes"].FromAppsDir)
	assert.Equal(t, "notes.client_url", bySlug["notes"].ClientURLFlag())

	drive := bySlug["drive"]
	assert.Equal(t, "io.cozy.apps/drive", drive.ID())
	assert.Equal(t, "drive.client_url", drive.ClientURLFlag())
	assert.NotNil(t, drive.FindIntent("pick", "io.cozy.files"))
	assert.Empty(t, drive.Permissions(), "only the fields of the intents are read")

	mail := bySlug["mail"]
	assert.True(t, mail.FromAppsDir)
	assert.Empty(t, mail.ServiceURLFlag(), "the manifest of the directory wins")
	assert.NotNil(t, mail.FindIntent("OPEN", "io.cozy.mails"))
}
