package files

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/cozy/cozy-stack/web/errors"
	"github.com/cozy/cozy-stack/web/realtime"
	"github.com/gavv/httpexpect/v2"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	linkPointerID   = "5d7d2c3e-0c4b-4f4e-9a57-3f2f6f1b2a10"
	linkLegacyID    = "legacy-document-7f3a"
	linkPointerMIME = "application/vnd.twake.docs"
)

// createLinkPointers writes in a folder a pointer adopted from a legacy one,
// with its identity in its pointer field and its metadata and an older
// version, and a legacy pointer with its identity in its metadata only.
func createLinkPointers(t *testing.T, inst *instance.Instance, dirID string) (string, string) {
	t.Helper()
	fs := inst.VFS()
	legacy, err := vfs.NewFileDoc("Old.docs-note", dirID, 0, nil, linkPointerMIME, "text", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	legacy.Metadata = vfs.Metadata{"externalId": linkLegacyID}
	f, err := fs.CreateFile(legacy, nil)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	doc, err := vfs.NewFileDoc("Plan.docs-note", dirID, -1, nil, linkPointerMIME, "text", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	doc.SetNewPointer(vfs.Pointer{ExternalID: linkPointerID, Role: "writer"})
	doc.Metadata = vfs.Metadata{"externalId": linkPointerID}
	f, err = fs.CreateFile(doc, nil)
	require.NoError(t, err)
	_, err = f.Write([]byte("first"))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	old, err := fs.FileByID(doc.ID())
	require.NoError(t, err)
	updated := old.Clone().(*vfs.FileDoc)
	updated.ByteSize = -1
	updated.MD5Sum = nil
	f, err = fs.CreateFile(updated, old)
	require.NoError(t, err)
	_, err = f.Write([]byte("second"))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	return doc.ID(), legacy.ID()
}

// TestLinkGetsPointersWithoutTheirIdentity checks that a public link gets the
// pointers with their pointer field and role, but without the external
// identity, on every route of the files.
func TestLinkGetsPointersWithoutTheirIdentity(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	require.NoError(t, loadLocale(), "Could not load default locale translations")
	testutils.NeedCouchdb(t)
	config.GetConfig().Fs.URL = &url.URL{Scheme: "file", Host: "localhost", Path: t.TempDir()}
	config.GetConfig().Fs.Versioning.MaxNumberToKeep = 2
	config.GetConfig().Fs.Versioning.MinDelayBetweenTwoVersions = 0
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	_, token := setup.GetTestClient(consts.Files)
	ts := setup.GetTestServerMultipleRoutes(map[string]func(*echo.Group){
		"/files":    Routes,
		"/realtime": realtime.Routes,
	})
	ts.Config.Handler.(*echo.Echo).HTTPErrorHandler = errors.ErrorHandler
	t.Cleanup(ts.Close)
	client := func(t *testing.T) *httpexpect.Expect { return testutils.CreateTestClient(t, ts.URL) }

	shared, err := vfs.Mkdir(inst.VFS(), "/Shared", nil)
	require.NoError(t, err)
	pointerID, legacyID := createLinkPointers(t, inst, shared.ID())

	rules := func(values ...string) permission.Set {
		return permission.Set{permission.Rule{Type: consts.Files, Verbs: permission.Verbs(permission.GET), Values: values}}
	}
	link := func(name string, set permission.Set) string {
		code, err := inst.MakeJWT(consts.ShareAudience, name, "io.cozy.files", "", time.Now())
		require.NoError(t, err)
		_, err = permission.CreateShareSet(inst, &permission.Permission{Type: "app", Permissions: set},
			"", map[string]string{name: code}, nil, permission.Permission{Permissions: set}, nil, false)
		require.NoError(t, err)
		return code
	}
	folderLink := link("folder", rules(shared.ID()))
	wholeLink := link("whole", rules())

	// A legacy pointer without the pointer field keeps its metadata.
	hidden := func(t *testing.T, body string) {
		t.Helper()
		assert.NotContains(t, body, linkPointerID)
		assert.Contains(t, body, linkLegacyID)
	}
	get := func(t *testing.T, code, path string) string {
		t.Helper()
		return client(t).GET(path).WithHeader("Authorization", "Bearer "+code).
			Expect().Status(http.StatusOK).Body().Raw()
	}

	t.Run("TheOwnerGetsTheIdentity", func(t *testing.T) {
		assert.Contains(t, get(t, token, "/files/"+pointerID), linkPointerID)
		assert.Contains(t, get(t, token, "/files/"+legacyID), linkLegacyID)
	})

	t.Run("Read", func(t *testing.T) {
		body := get(t, folderLink, "/files/"+pointerID)
		assert.NotContains(t, body, linkPointerID)
		assert.Contains(t, body, `"pointer":{"role":"writer"}`)
		assert.Contains(t, body, consts.FilesVersions)
		assert.Contains(t, get(t, folderLink, "/files/"+legacyID), linkLegacyID)
	})

	t.Run("List", func(t *testing.T) {
		for _, path := range []string{"/files/" + shared.ID(), "/files/" + shared.ID() + "/relationships/contents"} {
			body := get(t, folderLink, path)
			hidden(t, body)
			assert.Contains(t, body, `"pointer":{"role":"writer"}`)
		}
	})

	t.Run("Find", func(t *testing.T) {
		for _, fields := range []string{``, `, "fields": ["name", "pointer", "metadata"]`} {
			body := client(t).POST("/files/_find").WithHeader("Authorization", "Bearer "+wholeLink).
				WithHeader("Content-Type", "application/json").
				WithBytes([]byte(`{"selector": {"dir_id": "` + shared.ID() + `"}` + fields + `}`)).
				Expect().Status(http.StatusOK).Body().Raw()
			hidden(t, body)
			assert.Contains(t, body, `"pointer":{"role":"writer"}`)
		}
	})

	t.Run("Changes", func(t *testing.T) {
		body := client(t).GET("/files/_changes").WithQuery("include_docs", "true").
			WithHeader("Authorization", "Bearer "+wholeLink).
			Expect().Status(http.StatusOK).Body().Raw()
		hidden(t, body)
		assert.True(t, strings.Contains(body, `"pointer":{"role":"writer"}`), body)
	})

	t.Run("Realtime", func(t *testing.T) {
		e := client(t)
		ws := e.GET("/realtime/").WithWebsocketUpgrade().
			Expect().Status(http.StatusSwitchingProtocols).Websocket()
		defer ws.Disconnect()
		ws.WriteText(fmt.Sprintf(`{"method": "AUTH", "payload": "%s"}`, folderLink))
		ws.WriteText(fmt.Sprintf(`{"method": "SUBSCRIBE", "payload": {"type": "io.cozy.files", "id": "%s"}}`, pointerID))
		// The commands are handled in order: the error tells that the watch is ready
		ws.WriteText(`{"method": "PING"}`).Expect().TextMessage().Body().Contains("method not allowed")

		e.PATCH("/files/"+pointerID).
			WithHeader("Authorization", "Bearer "+token).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(`{"data": {"type": "io.cozy.files", "id": "` + pointerID + `", "attributes": {"tags": ["plan"]}}}`)).
			Expect().Status(http.StatusOK)

		msg := ws.Expect().TextMessage().Body().Raw()
		assert.NotContains(t, msg, linkPointerID)
		assert.Contains(t, msg, `"pointer":{"role":"writer"}`)
	})
}
