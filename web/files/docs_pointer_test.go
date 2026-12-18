package files

import (
	"net/url"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/cozy/cozy-stack/web/errors"
	"github.com/gavv/httpexpect/v2"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

func TestPointerOrdinaryFileWrites(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	require.NoError(t, loadLocale())
	testutils.NeedCouchdb(t)
	config.GetConfig().Fs.URL = &url.URL{Scheme: "file", Host: "localhost", Path: t.TempDir()}
	config.GetConfig().Fs.Versioning.MaxNumberToKeep = 2
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	_, token := setup.GetTestClient(consts.Files)
	ts := setup.GetTestServer("/files", Routes)
	ts.Config.Handler.(*echo.Echo).HTTPErrorHandler = errors.ErrorHandler
	t.Cleanup(ts.Close)

	e := testutils.CreateTestClient(t, ts.URL)
	auth := "Bearer " + token
	apiJSON := httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}
	forged := map[string]string{
		"externalId": "ordinary-id", "externalRole": "ordinary-role",
		"externalAsOf": "ordinary-date", "externalCopyOf": "ordinary-origin",
	}
	metadata := func(label string) vfs.Metadata {
		fields := vfs.Metadata{"label": label}
		for k, value := range forged {
			fields[k] = value
		}
		return fields
	}
	uploadMetadata := func(label string) string {
		return e.POST("/files/upload/metadata").
			WithHeader("Authorization", auth).
			WithJSON(map[string]any{"data": map[string]any{"type": consts.FilesMetadata, "attributes": metadata(label)}}).
			Expect().Status(201).JSON(apiJSON).Path("$.data.id").String().NotEmpty().Raw()
	}
	first := uploadMetadata("upload")
	id := e.POST("/files/").
		WithHeader("Authorization", auth).
		WithHeader("Content-Type", "text/plain").
		WithQuery("Name", "ordinary.txt").WithQuery("Type", "file").WithQuery("MetadataID", first).
		WithBytes([]byte("one")).
		Expect().Status(201).JSON(apiJSON).Path("$.data.id").String().NotEmpty().Raw()
	readFile := func() *vfs.FileDoc {
		doc, err := inst.VFS().FileByID(id)
		require.NoError(t, err)
		return doc
	}
	doc := readFile()
	require.Nil(t, doc.Pointer)
	require.Equal(t, metadata("upload"), doc.Metadata)

	// Seed trusted state directly; the synchronization writer is not part of this change.
	local := &vfs.Pointer{
		ExternalID: "local-doc", Role: "reader", CopyOf: "local-file",
		AsOf: time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC),
	}
	doc.Pointer = local
	require.NoError(t, couchdb.UpdateDoc(inst, doc))

	fileURL := "/files/" + id
	e.PATCH(fileURL).WithHeader("Authorization", auth).
		WithJSON(map[string]any{"data": map[string]any{"type": consts.Files, "id": id, "attributes": map[string]any{
			"name": "ordinary.pdf",
		}}}).
		Expect().Status(422).JSON(apiJSON).Path("$.errors[0].source.parameter").String().Equal("name")
	unchanged := readFile()
	require.Equal(t, doc.Rev(), unchanged.Rev())
	require.Equal(t, "ordinary.txt", unchanged.DocName)
	require.Equal(t, "text/plain", unchanged.Mime)

	e.PATCH(fileURL).WithHeader("Authorization", auth).
		WithJSON(map[string]any{"data": map[string]any{"type": consts.Files, "id": id, "attributes": map[string]any{
			"metadata": metadata("patch"), "pointer": map[string]any{
				"externalId": "remote-doc", "role": "owner", "asOf": "2026-12-16T13:00:00Z", "copyOf": "remote-file",
			},
		}}}).
		Expect().Status(200)
	doc = readFile()
	require.Equal(t, local, doc.Pointer)
	require.Equal(t, metadata("patch"), doc.Metadata)

	second := uploadMetadata("overwrite")
	e.PUT(fileURL).WithHeader("Authorization", auth).WithHeader("Content-Type", "text/plain").
		WithQuery("MetadataID", second).WithBytes([]byte("two")).Expect().Status(200)
	doc = readFile()
	require.Equal(t, local, doc.Pointer)
	require.Equal(t, metadata("overwrite"), doc.Metadata)

	versionID := e.GET(fileURL).WithHeader("Authorization", auth).Expect().Status(200).
		JSON(apiJSON).Path("$.data.relationships.old_versions.data[0].id").String().NotEmpty().Raw()
	version := couchdb.JSONDoc{Type: consts.FilesVersions}
	require.NoError(t, couchdb.GetDoc(inst, consts.FilesVersions, versionID, &version))
	require.NotContains(t, version.M, "pointer")

	e.POST("/files/revert/"+versionID).WithHeader("Authorization", auth).Expect().Status(200)
	e.GET("/files/download/"+id).WithHeader("Authorization", auth).Expect().Status(200).Body().Equal("one")
	doc = readFile()
	require.Equal(t, local, doc.Pointer)
	require.Equal(t, metadata("patch"), doc.Metadata)

	for _, name := range []string{"Plan", "Plan v1.2", "Q3. Budget", "Notes 18.12.2026"} {
		t.Run(name, func(t *testing.T) {
			e := testutils.CreateTestClient(t, ts.URL)
			e.PATCH(fileURL).WithHeader("Authorization", auth).
				WithJSON(map[string]any{"data": map[string]any{"type": consts.Files, "id": id, "attributes": map[string]any{
					"name": name,
				}}}).
				Expect().Status(200).JSON(apiJSON).Path("$.data.attributes.name").String().Equal(name)
			saved, err := inst.VFS().FileByID(id)
			require.NoError(t, err)
			require.Equal(t, name, saved.DocName)
			require.Equal(t, doc.Mime, saved.Mime)
			require.Equal(t, doc.Class, saved.Class)
			require.Equal(t, local, saved.Pointer)
		})
	}
}
