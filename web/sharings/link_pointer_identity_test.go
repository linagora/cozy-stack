package sharings_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/assets/dynamic"
	build "github.com/cozy/cozy-stack/pkg/config"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/crypto"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/cozy/cozy-stack/web"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/cozy/cozy-stack/web/permissions"
	"github.com/cozy/cozy-stack/web/realtime"
	"github.com/cozy/cozy-stack/web/statik"
	"github.com/gavv/httpexpect/v2"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestLinkOnADriveGetsPointersWithoutTheirIdentity checks that a public link
// on a folder of a shared drive gets its pointers without their external
// identity, by the routes of the drive and its realtime, and that a member
// still gets it.
func TestLinkOnADriveGetsPointersWithoutTheirIdentity(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	build.BuildMode = build.ModeDev
	config.GetConfig().Assets = "../../assets"
	_ = web.LoadSupportedLocales()
	testutils.NeedCouchdb(t)
	render, _ := statik.NewDirRenderer("../../assets")
	middlewares.BuildTemplates()
	require.NoError(t, dynamic.InitDynamicAssetFS(config.FsURL().String()))

	acme, acmeToken, tsA := newDriveOwnerTestServerWithOptions(t, strings.ReplaceAll(t.Name(), "/", "_")+"_acme", nil, render,
		map[string]func(*echo.Group){
			"/permissions": permissions.Routes,
			"/realtime":    realtime.Routes,
		})
	eA := newSharingExpect(t, tsA.URL)
	sharingID, driveRootID, _ := createSharedDrive(t, DriveCreationMethodLegacy, acme, acmeToken, tsA.URL,
		"Drive "+crypto.GenerateRandomString(10), "drive", nil)
	meetingsID := createDirectory(t, eA, driveRootID, "Meetings", acmeToken)

	const externalID = "5d7d2c3e-0c4b-4f4e-9a57-3f2f6f1b2a10"
	doc, err := vfs.NewFileDoc("Plan.docs-note", meetingsID, 0, nil, "application/vnd.twake.docs", "text", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	doc.SetNewPointer(vfs.Pointer{ExternalID: externalID, Role: "writer"})
	f, err := acme.VFS().CreateFile(doc, nil)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	member := getSharedDriveInteractCode(t, acme, sharingID, "betty@example.net")
	payload := makeSharedDrivePermissionPayloadWithVerbs(t, consts.Files, []string{meetingsID}, []string{"GET"}, nil)
	link := eA.POST("/permissions").WithQuery("codes", "link").
		WithHeader("Authorization", "Bearer "+acmeToken).
		WithHeader("Content-Type", jsonAPIContentType).
		WithBytes(payload).Expect().Status(http.StatusOK).
		JSON(httpexpect.ContentOpts{MediaType: jsonAPIContentType}).
		Object().Path("$.data.attributes.codes.link").String().NotEmpty().Raw()
	hidden := func(t *testing.T, body string) {
		t.Helper()
		assert.NotContains(t, body, externalID)
		assert.Contains(t, body, `"pointer":{"role":"writer"}`)
	}
	get := func(t *testing.T, code, path string) string {
		t.Helper()
		return newSharingExpect(t, tsA.URL).GET(path).WithHeader("Authorization", "Bearer "+code).
			Expect().Status(http.StatusOK).Body().Raw()
	}
	drive := "/sharings/drives/" + sharingID

	t.Run("AMemberGetsTheIdentity", func(t *testing.T) {
		assert.Contains(t, get(t, member, "/files/"+doc.ID()), externalID)
	})

	t.Run("ReadAndList", func(t *testing.T) {
		hidden(t, get(t, link, drive+"/"+doc.ID()))
		hidden(t, get(t, link, drive+"/"+meetingsID))
		hidden(t, get(t, link, "/files/"+meetingsID))
	})

	t.Run("Realtime", func(t *testing.T) {
		e := newSharingExpect(t, tsA.URL)
		// The realtime of a drive needs a link on its root.
		payload := makeSharedDrivePermissionPayloadWithVerbs(t, consts.Files, []string{driveRootID}, []string{"GET"}, nil)
		rootLink := e.POST("/permissions").WithQuery("codes", "link").
			WithHeader("Authorization", "Bearer "+acmeToken).
			WithHeader("Content-Type", jsonAPIContentType).
			WithBytes(payload).Expect().Status(http.StatusOK).
			JSON(httpexpect.ContentOpts{MediaType: jsonAPIContentType}).
			Object().Path("$.data.attributes.codes.link").String().NotEmpty().Raw()
		ws := e.GET(drive + "/realtime").WithWebsocketUpgrade().
			Expect().Status(http.StatusSwitchingProtocols).Websocket()
		defer ws.Disconnect()
		authDriveRealtime(t, ws, rootLink)
		e.PATCH("/files/"+doc.ID()).
			WithHeader("Authorization", "Bearer "+acmeToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(`{"data": {"type": "io.cozy.files", "id": "` + doc.ID() + `", "attributes": {"tags": ["plan"]}}}`)).
			Expect().Status(http.StatusOK)
		hidden(t, ws.Expect().TextMessage().Body().Raw())
	})

	t.Run("PreviewOfASharing", func(t *testing.T) {
		classicID := createRootDirectory(t, eA, "Classic", acmeToken)
		doc, err := vfs.NewFileDoc("Plan.docs-note", classicID, 0, nil, "application/vnd.twake.docs", "text", time.Now(), false, false, false, nil)
		require.NoError(t, err)
		doc.SetNewPointer(vfs.Pointer{ExternalID: externalID, Role: "writer"})
		f, err := acme.VFS().CreateFile(doc, nil)
		require.NoError(t, err)
		require.NoError(t, f.Close())
		s := createTestSharing(t, acme, classicID, false)
		preview, err := s.CreatePreviewPermissions(acme)
		require.NoError(t, err)
		code := preview.Codes["bob@example.net"]
		require.NotEmpty(t, code)

		hidden(t, get(t, code, "/files/"+doc.ID()))
		hidden(t, get(t, code, "/files/"+classicID))
		assert.Contains(t, get(t, getSharedDriveInteractCode(t, acme, s.SID, "bob@example.net"), "/files/"+doc.ID()), externalID)
	})
}
