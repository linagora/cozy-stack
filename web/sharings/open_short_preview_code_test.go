package sharings_test

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/gavv/httpexpect/v2"
	"github.com/stretchr/testify/require"
)

const docxMime = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"

// The open route of a drive gives a member the short code of their
// share-preview permission, when they can only read the file. Drive sends this
// code as is to the instance of the owner, where the document opens. The short
// code must find its member like the long code does, and it must open no more
// than the long code opens.
func TestOpenOfficeWithShortPreviewCode(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	configured := config.GetConfig().Office
	t.Cleanup(func() { config.GetConfig().Office = configured })
	config.GetConfig().Office = map[string]config.Office{
		config.DefaultInstanceContext: {OnlyOfficeURL: "https://documentserver.example", InboxSecret: "inbox", OutboxSecret: "outbox"},
	}
	eA, _, eD := env.createClients(t)

	// Betty can write in the drive, Dave can only read.
	driveID, driveRootID, _ := createSharedDrive(t, DriveCreationMethodFromFolder,
		env.acme, env.acmeToken, env.tsA.URL, "Short code drive", "drive",
		[]RecipientInfo{
			{Name: "Betty", Email: "betty@example.net"},
			{Name: "Dave", Email: "dave@example.net", ReadOnly: true},
		})
	fileID := createFileWithMime(t, eA, driveRootID, "report.docx", env.acmeToken, docxMime)
	acceptSharedDrive(t, env.acme, env.betty, "Betty", env.tsA.URL, env.tsB.URL, driveID)
	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, driveID)

	openPath := "/sharings/drives/" + driveID + "/office/" + fileID + "/open"
	daveCode := openSharecode(t, eD, openPath, env.daveToken)
	require.Len(t, daveCode, consts.ShortCodeLen)
	require.Equal(t, "share-preview", permissionTypeOf(t, eA, daveCode))

	// Drive opens the document on the instance of the owner with the code that
	// the open route of the drive gave.
	open := func(t *testing.T, code string) *httpexpect.Response {
		t.Helper()
		return newOpenClient(t, env.acme).GET("/office/"+fileID+"/open").
			WithHeader("Authorization", "Bearer "+code).
			Expect()
	}
	// The member is named after themselves and gets their own code back, never
	// one that writes, and the document opens in the view mode.
	requireViewMode := func(t *testing.T, res *httpexpect.Response, name, code string) {
		t.Helper()
		attrs := res.Status(http.StatusOK).
			JSON(httpexpect.ContentOpts{MediaType: jsonAPIContentType}).
			Object().Path("$.data.attributes").Object()
		attrs.Value("public_name").String().IsEqual(name)
		attrs.Value("sharecode").String().IsEqual(code)
		onlyoffice := attrs.Value("onlyoffice").Object()
		onlyoffice.Path("$.document.permissions.edit").Boolean().IsFalse()
		onlyoffice.Path("$.editorConfig.mode").String().IsEqual("view")
	}

	t.Run("ReadOnlyMemberOpensInViewMode", func(t *testing.T) {
		requireViewMode(t, open(t, daveCode), "Dave", daveCode)
	})

	t.Run("LongCodeOfTheMemberOpensInViewMode", func(t *testing.T) {
		preview, err := permission.GetForSharePreview(env.acme, driveID)
		require.NoError(t, err)
		longCode := preview.Codes["dave@example.net"]
		require.NotEmpty(t, longCode)
		require.NotEqual(t, daveCode, longCode)
		// The answer carries the short code of the member, as for the short code.
		requireViewMode(t, open(t, longCode), "Dave", daveCode)
	})

	t.Run("WriterWhoAskedForTheViewModeStaysInIt", func(t *testing.T) {
		eA, eB, _ := env.createClients(t)
		bettyCode := eB.GET(openPath).
			WithQuery("ReadOnly", "true").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(http.StatusOK).
			JSON(httpexpect.ContentOpts{MediaType: jsonAPIContentType}).
			Object().Path("$.data.attributes.sharecode").String().NotEmpty().Raw()
		require.Equal(t, "share-preview", permissionTypeOf(t, eA, bettyCode))
		requireViewMode(t, open(t, bettyCode), "Betty", bettyCode)
	})

	t.Run("CodeOfAnotherDriveIsRefused", func(t *testing.T) {
		eA, _, eD := env.createClients(t)
		otherID, otherRootID, _ := createSharedDrive(t, DriveCreationMethodFromFolder,
			env.acme, env.acmeToken, env.tsA.URL, "Another drive", "drive",
			[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: true}})
		otherFileID := createFileWithMime(t, eA, otherRootID, "other.docx", env.acmeToken, docxMime)
		acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, otherID)
		otherCode := openSharecode(t, eD, "/sharings/drives/"+otherID+"/office/"+otherFileID+"/open", env.daveToken)
		require.NotEqual(t, daveCode, otherCode)
		require.Equal(t, "share-preview", permissionTypeOf(t, eA, otherCode))

		open(t, otherCode).Status(http.StatusForbidden)
	})

	t.Run("UnknownCodeIsRefused", func(t *testing.T) {
		open(t, "abcdefghijkl").Status(http.StatusForbidden)
	})

	t.Run("CodeOfARevokedMemberIsRefused", func(t *testing.T) {
		eA, _, _ := env.createClients(t)
		s, err := sharing.FindSharing(env.acme, driveID)
		require.NoError(t, err)
		daveIndex := -1
		for i, m := range s.Members {
			if m.Email == "dave@example.net" {
				daveIndex = i
			}
		}
		require.Positive(t, daveIndex)
		eA.DELETE("/sharings/"+driveID+"/recipients/"+strconv.Itoa(daveIndex)).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(http.StatusNoContent)

		open(t, daveCode).Status(http.StatusBadRequest)
	})
}
