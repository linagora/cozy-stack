package move

import (
	"archive/zip"
	"bytes"
	"testing"

	"github.com/cozy/cozy-stack/model/oauth"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestImportSkipsPrivateDocuments(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	entries := map[string]string{
		ExportDataDir + "/" + consts.FilesRecents + "/file-id.json": `{
			"_id": "file-id",
			"_rev": "1-abc",
			"name": "report.docx",
			"last_activity_at": "2026-10-26T10:00:00Z",
			"schema_version": 1
		}`,
		ExportDataDir + "/" + consts.OAuthAccessCodes + "/planted-code.json": `{
			"_id": "planted-code",
			"_rev": "1-abc",
			"client_id": "client-id",
			"issued_at": 1,
			"scope": "io.cozy.files"
		}`,
		ExportDataDir + "/" + consts.PointerFolders + "/docs.json": `{
			"_id": "docs",
			"_rev": "1-abc",
			"directory_id": "archive-folder-id"
		}`,
		ExportDataDir + "/io.cozy.foos/foo-id.json": `{"_id": "foo-id", "_rev": "1-abc"}`,
	}
	for name, content := range entries {
		w, err := zw.Create(name)
		require.NoError(t, err)
		_, err = w.Write([]byte(content))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	require.NoError(t, err)

	im := &importer{
		inst:            inst,
		fs:              inst.VFS(),
		servicesInError: make(map[string]bool),
	}
	require.NoError(t, im.importZip(zr))

	var doc couchdb.JSONDoc
	err = couchdb.GetDoc(inst, consts.FilesRecents, "file-id", &doc)
	assert.True(t, couchdb.IsNotFoundError(err), "the recents must not be imported, got %v", err)
	err = couchdb.GetDoc(inst, consts.OAuthAccessCodes, "planted-code", &doc)
	assert.True(t, couchdb.IsNotFoundError(err), "the access codes must not be imported, got %v", err)
	err = couchdb.GetDoc(inst, consts.PointerFolders, "docs", &doc)
	assert.True(t, couchdb.IsNotFoundError(err), "the local binding must not be imported, got %v", err)
	assert.NoError(t, couchdb.GetDoc(inst, "io.cozy.foos", "foo-id", &doc),
		"the other documents of the archive are imported")
}

func TestImportSkipsAccounts(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	entries := map[string]string{
		consts.Accounts:            "account",
		"io-cozy-accounts":         "alias",
		"IO.COZY.ACCOUNTS":         "upper",
		consts.SoftDeletedAccounts: "soft-deleted",
	}
	for doctype, id := range entries {
		w, err := zw.Create(ExportDataDir + "/" + doctype + "/" + id + ".json")
		require.NoError(t, err)
		_, err = w.Write([]byte(`{"_id": "` + id + `", "_rev": "1-abc", "auth": {"credentials_encrypted": "box"}}`))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	require.NoError(t, err)

	im := &importer{
		inst:            inst,
		fs:              inst.VFS(),
		servicesInError: make(map[string]bool),
		options:         ImportOptions{MoveFrom: &FromOptions{URL: "https://source.example"}},
	}
	require.NoError(t, im.importZip(zr))

	for _, id := range entries {
		var doc couchdb.JSONDoc
		for _, doctype := range []string{consts.Accounts, consts.SoftDeletedAccounts} {
			err = couchdb.GetDoc(inst, doctype, id, &doc)
			assert.True(t, couchdb.IsNotFoundError(err), "%s/%s must not be imported, got %v", doctype, id, err)
		}
	}
}

func TestImportResetsOAuthClientTrust(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create(ExportDataDir + "/" + consts.OAuthClients + "/client-id.json")
	require.NoError(t, err)
	_, err = w.Write([]byte(`{
		"_id": "client-id",
		"_rev": "1-abc",
		"client_name": "imported",
		"redirect_uris": ["https://example.org/oauth/callback"],
		"software_id": "github.com/cozy/cozy-test",
		"flagship": true,
		"certified_from_store": true,
		"created_at_onboarding": true,
		"oidc_session_id": "some-sid"
	}`))
	require.NoError(t, err)
	require.NoError(t, zw.Close())
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	require.NoError(t, err)

	im := &importer{
		inst:            inst,
		fs:              inst.VFS(),
		servicesInError: make(map[string]bool),
	}
	require.NoError(t, im.importZip(zr))

	client, err := oauth.FindClient(inst, "client-id")
	require.NoError(t, err)
	assert.Equal(t, "imported", client.ClientName)
	assert.False(t, client.Flagship)
	assert.False(t, client.CertifiedFromStore)
	assert.False(t, client.CreatedAtOnboarding)
	assert.Empty(t, client.OIDCSessionID)
}

func TestImportTrashedFolders(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()

	// The export writes the parents first, and the content after its document.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	docs := ExportDataDir + "/" + consts.Files + "/"
	for _, entry := range [][2]string{
		{docs + "dir-a.json", `{"_id": "dir-a", "_rev": "1-abc", "type": "directory", "name": "A",
			"dir_id": "` + consts.TrashDirID + `", "path": "/.cozy_trash/A", "restore_path": "/"}`},
		{docs + "dir-b.json", `{"_id": "dir-b", "_rev": "1-abc", "type": "directory", "name": "B",
			"dir_id": "dir-a", "path": "/.cozy_trash/A/B"}`},
		{docs + "file-c.json", `{"_id": "file-c", "_rev": "1-abc", "type": "file", "name": "c.txt",
			"dir_id": "dir-b", "size": "3", "trashed": true, "mime": "text/plain", "class": "text"}`},
		{ExportFilesDir + "/.cozy_trash/A/B/c.txt", "foo"},
	} {
		w, err := zw.Create(entry[0])
		require.NoError(t, err)
		_, err = w.Write([]byte(entry[1]))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	require.NoError(t, err)

	im := &importer{
		inst:            inst,
		fs:              inst.VFS(),
		servicesInError: make(map[string]bool),
	}
	require.NoError(t, im.importZip(zr))

	dir, err := inst.VFS().DirByPath("/.cozy_trash/A/B")
	require.NoError(t, err)
	assert.Equal(t, "dir-b", dir.ID())
	file, err := inst.VFS().FileByPath("/.cozy_trash/A/B/c.txt")
	require.NoError(t, err)
	assert.True(t, file.Trashed)
}

func TestImportSkipsTheLocalSettingsByTheirID(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	// Before the vault is set up, the document may not exist, so a write creates it.
	var old couchdb.JSONDoc
	if err := couchdb.GetDoc(inst, consts.Settings, consts.BitwardenSettingsID, &old); err == nil {
		old.Type = consts.Settings
		require.NoError(t, couchdb.DeleteDoc(inst, &old))
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	entries := map[string]string{
		"planted":              consts.BitwardenSettingsID,
		"io.cozy.settings.foo": "io.cozy.settings.foo",
		// The export joins the entry path, which collapses the repeated slash.
		"app/foo": "app//foo",
	}
	for name, id := range entries {
		w, err := zw.Create(ExportDataDir + "/" + consts.Settings + "/" + name + ".json")
		require.NoError(t, err)
		_, err = w.Write([]byte(`{"_id": "` + id + `", "encrypted_organization_key": "box"}`))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	require.NoError(t, err)

	im := &importer{
		inst:            inst,
		fs:              inst.VFS(),
		servicesInError: make(map[string]bool),
	}
	require.NoError(t, im.importZip(zr))

	var doc couchdb.JSONDoc
	err = couchdb.GetDoc(inst, consts.Settings, consts.BitwardenSettingsID, &doc)
	assert.True(t, couchdb.IsNotFoundError(err), "the bitwarden settings must not be imported, got %v", err)
	for _, id := range []string{"io.cozy.settings.foo", "app//foo"} {
		assert.NoError(t, couchdb.GetDoc(inst, consts.Settings, id, &doc), "%s must be imported", id)
	}
}
