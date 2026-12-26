package files

import (
	"net/url"
	"testing"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/session"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/cozy/cozy-stack/web/errors"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

// A person renames a pointer in Drive: the rename is captured, with the name
// before, so that the app of the document can take it as its title.
func TestPointerRenameCapture(t *testing.T) {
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
	patch := func(id, attributes string) {
		t.Helper()
		e.PATCH("/files/"+id).WithHeader("Authorization", auth).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(`{"data": {"type": "io.cozy.files", "id": "` + id + `", "attributes": ` + attributes + `}}`)).
			Expect().Status(200)
	}
	pointerOf := func(name string, identity *vfs.Pointer) *vfs.FileDoc {
		t.Helper()
		created := createRecentsFile(t, inst, name)
		doc, err := inst.VFS().FileByID(created.ID())
		require.NoError(t, err)
		doc.Mime = "application/vnd.twake.docs"
		doc.Pointer = identity
		require.NoError(t, couchdb.UpdateDoc(inst, doc))
		return doc
	}
	doc := pointerOf("Plan.docs-note", &vfs.Pointer{ExternalID: "doc", Role: "editor"})
	copied := pointerOf("Copy.docs-note", &vfs.Pointer{ExternalID: "doc", CopyOf: "source"})
	ordinary := createRecentsFile(t, inst, "notes.txt")
	folder, err := vfs.Mkdir(inst.VFS(), "/Elsewhere", nil)
	require.NoError(t, err)
	events(t)

	// Off by default: nothing is captured.
	patch(doc.ID(), `{"name": "Draft.docs-note"}`)
	for _, ev := range events(t) {
		require.NotEqual(t, capture.Renamed, ev.Action)
	}
	config.GetConfig().PointerRenameEvents = true
	t.Cleanup(func() { config.GetConfig().PointerRenameEvents = false })

	patch(doc.ID(), `{"name": "Budget.docs-note"}`)
	got := events(t)
	require.Len(t, got, 1)
	require.Equal(t, capture.Renamed, got[0].Action)
	require.Equal(t, "Budget.docs-note", got[0].Item.Name)
	require.Equal(t, &vfs.Pointer{ExternalID: "doc", Role: "editor"}, got[0].Item.Pointer)
	require.NotNil(t, got[0].Before)
	require.Equal(t, "Draft.docs-note", got[0].Before.Name)
	require.True(t, got[0].Actor.Owner)

	// The batch route captures it too.
	e.PATCH("/files/").WithHeader("Authorization", auth).
		WithHeader("Content-Type", "application/vnd.api+json").
		WithBytes([]byte(`{"data": [{"type": "io.cozy.files", "id": "` + doc.ID() + `", "attributes": {"name": "Roadmap.docs-note"}}]}`)).
		Expect().Status(204)
	got = events(t)
	require.Len(t, got, 1)
	require.Equal(t, capture.Renamed, got[0].Action)
	require.Equal(t, "Budget.docs-note", got[0].Before.Name)

	// No rename: the same name, a move (the move PR tells it), a copy waiting
	// for its document, an ordinary file.
	patch(doc.ID(), `{"name": "Roadmap.docs-note"}`)
	patch(doc.ID(), `{"name": "Moved.docs-note", "dir_id": "`+folder.ID()+`"}`)
	patch(copied.ID(), `{"name": "Copy 2.docs-note"}`)
	patch(ordinary.ID(), `{"name": "notes 2.txt"}`)
	for _, ev := range events(t) {
		require.NotEqual(t, capture.Renamed, ev.Action, "%s", ev.Item.Name)
	}
}
