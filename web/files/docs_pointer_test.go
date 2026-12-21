package files

import (
	"net/url"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/session"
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
}

func TestPointerTrashCapture(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	config.GetConfig().Fs.URL = &url.URL{Scheme: "file", Host: "localhost", Path: t.TempDir()}
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	sess, err := session.New(inst, session.LongRun, "")
	require.NoError(t, err)
	createRecentsApp(t, inst, "drive")
	ts := setup.GetTestServer("/files", Routes, func(r *echo.Echo) *echo.Echo {
		r.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
			return func(c echo.Context) error {
				c.Set("session", sess)
				return next(c)
			}
		})
		return r
	})
	ts.Config.Handler.(*echo.Echo).HTTPErrorHandler = errors.ErrorHandler
	t.Cleanup(ts.Close)
	e := testutils.CreateTestClient(t, ts.URL)
	auth := "Bearer " + inst.BuildAppToken("drive", sess.ID())
	events := testutils.CaptureEvents(inst)

	created := createRecentsFile(t, inst, "Plan.docs-note")
	doc, err := inst.VFS().FileByID(created.ID())
	require.NoError(t, err)
	pointer := &vfs.Pointer{ExternalID: "doc", Role: "editor"}
	doc.Pointer = pointer
	require.NoError(t, couchdb.UpdateDoc(inst, doc))

	e.DELETE("/files/"+doc.ID()).WithHeader("Authorization", auth).Expect().Status(200)
	e.POST("/files/trash/"+doc.ID()).WithHeader("Authorization", auth).Expect().Status(200)
	e.PATCH("/files/"+doc.ID()).WithHeader("Authorization", auth).
		WithHeader("Content-Type", "application/vnd.api+json").
		WithBytes([]byte(`{"data": {"type": "io.cozy.files", "id": "` + doc.ID() + `", "attributes": {"move_to_trash": true}}}`)).
		Expect().Status(200)
	e.POST("/files/trash/"+doc.ID()).WithHeader("Authorization", auth).Expect().Status(200)
	// A batch where only the pointer exists: one event, for the pointer.
	e.PATCH("/files/").WithHeader("Authorization", auth).
		WithHeader("Content-Type", "application/vnd.api+json").
		WithBytes([]byte(`{"data": [
			{"type": "io.cozy.files", "id": "` + doc.ID() + `", "attributes": {"move_to_trash": true}},
			{"type": "io.cozy.files", "id": "missing", "attributes": {"move_to_trash": true}}
		]}`)).
		Expect().Status(404)

	var actions []capture.Action
	var dirIDs []string
	var last time.Time
	for _, ev := range events(t) {
		if ev.Item.ID != doc.ID() || (ev.Action != capture.Trashed && ev.Action != capture.Restored) {
			continue
		}
		actions = append(actions, ev.Action)
		dirIDs = append(dirIDs, ev.Item.DirID)
		require.Equal(t, pointer, ev.Item.Pointer)
		require.True(t, ev.Actor.Owner)
		require.False(t, ev.Actor.Service)
		// The time of the write, which orders the events of the file.
		require.True(t, ev.Item.UpdatedAt.After(last))
		last = ev.Item.UpdatedAt
	}
	require.Equal(t, []capture.Action{capture.Trashed, capture.Restored, capture.Trashed, capture.Restored, capture.Trashed}, actions)
	require.Equal(t, []string{consts.TrashDirID, consts.RootDirID, consts.TrashDirID, consts.RootDirID, consts.TrashDirID}, dirIDs)
}
