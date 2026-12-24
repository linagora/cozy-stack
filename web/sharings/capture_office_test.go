package sharings_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/office"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/gavv/httpexpect/v2"
	jwt "github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCaptureOfOfficeSaves(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, env.firstSharingID)
	eA, eB, eD := env.createClients(t)
	eOffice := newOpenClient(t, env.acme)
	ownerToken := desktopToken(t, env.acme)
	events := testutils.CaptureEvents(env.acme)

	perms := permission.Set{{Type: consts.Files, Verbs: permission.ALL, Values: []string{env.firstRootDirID}}}
	linkCode, err := env.acme.CreateShareCode("link", "")
	require.NoError(t, err)
	link, err := permission.CreateShareSet(env.acme,
		&permission.Permission{Type: permission.TypeWebapp, Permissions: perms}, consts.Apps+"/drive",
		map[string]string{"link": linkCode}, nil, permission.Permission{Permissions: perms}, nil, false)
	require.NoError(t, err)

	betty := capture.Origin{
		Actor: capture.Actor{Name: "Betty", Email: "betty@example.net", Domain: strings.TrimPrefix(env.tsB.URL, "http://")},
		Via:   capture.Via{Type: capture.ViaSharing, ID: env.firstSharingID},
	}
	visitor := capture.Origin{
		Actor: capture.Actor{Anonymous: true},
		Via:   capture.Via{Type: capture.ViaLink, ID: link.ID()},
	}

	owner := capture.Origin{Actor: capture.Actor{Domain: env.acme.Domain, Owner: true}}

	// open opens the document, and returns the key of the session.
	open := func(t *testing.T, e *httpexpect.Expect, path, token, mode string) string {
		t.Helper()
		oo := e.GET(path+"/open").
			WithHeader("Authorization", "Bearer "+token).
			Expect().Status(http.StatusOK).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.data.attributes.onlyoffice").Object()
		oo.Value("editorConfig").Object().ValueEqual("mode", mode)
		return oo.Path("$.document.key").String().NotEmpty().Raw()
	}

	// The document server gives the path of the URL as the content.
	docserver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(r.URL.Path))
	}))
	defer docserver.Close()
	save := func(t *testing.T, key string, status int, content string) {
		t.Helper()
		params := office.CallbackParameters{Key: key, Status: status, URL: docserver.URL + "/" + content}
		token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"payload": params}).
			SignedString([]byte("outbox"))
		require.NoError(t, err)
		eOffice.POST("/office/callback").
			WithHeader("Authorization", "Bearer "+token).
			WithJSON(params).
			Expect().Status(http.StatusOK)
	}
	requireUpdated := func(t *testing.T, fileID string, origins ...capture.Origin) {
		t.Helper()
		var got []capture.Origin
		for _, e := range events(t) {
			assert.Equal(t, capture.Updated, e.Action)
			assert.Equal(t, fileID, e.Item.ID)
			got = append(got, e.Origin)
		}
		assert.ElementsMatch(t, origins, got)
	}

	newDocument := func(t *testing.T, name string) string {
		t.Helper()
		id := createFileWithMime(t, eA, env.meetingsDirID, name, env.acmeToken, "application/pdf")
		events(t)
		return id
	}
	driveRoute := "/sharings/drives/" + env.firstSharingID + "/office/"

	t.Run("EditorsOfTheSession", func(t *testing.T) {
		docID := newDocument(t, "edited.pdf")
		key := open(t, eOffice, "/office/"+docID, env.acmeToken, "edit")
		require.Equal(t, key, open(t, eD, driveRoute+docID, env.daveToken, "view"))
		save(t, key, office.StatusForceSaveRequested, "by-nobody")
		requireUpdated(t, docID)

		require.Equal(t, key, open(t, eOffice, "/office/"+docID, ownerToken, "edit"))
		require.Equal(t, key, open(t, eB, driveRoute+docID, env.bettyToken, "edit"))
		require.Equal(t, key, open(t, eB, driveRoute+docID, env.bettyToken, "edit"))
		require.Equal(t, key, open(t, eOffice, "/office/"+docID, linkCode, "edit"))
		save(t, key, office.StatusForceSaveRequested, "one")
		requireUpdated(t, docID, owner, betty, visitor)

		save(t, key, office.StatusForceSaveRequested, "one")
		requireUpdated(t, docID)

		save(t, key, office.StatusReadyForSaving, "two")
		requireUpdated(t, docID, owner, betty, visitor)
	})

	t.Run("ClosedWithoutChanges", func(t *testing.T) {
		docID := newDocument(t, "closed.pdf")
		key := open(t, eB, driveRoute+docID, env.bettyToken, "edit")
		save(t, key, office.StatusClosedWithoutChanges, "")
		require.Equal(t, key, open(t, eOffice, "/office/"+docID, linkCode, "edit"))
		save(t, key, office.StatusReadyForSaving, "by the visitor")
		requireUpdated(t, docID, visitor)
	})

	t.Run("ConflictCopy", func(t *testing.T) {
		docID := newDocument(t, "conflict.pdf")
		key := open(t, eB, driveRoute+docID, env.bettyToken, "edit")
		captureWriter{t, eA, ownerToken, "/files"}.overwrite(docID, "uploaded during the session")
		events(t)

		save(t, key, office.StatusReadyForSaving, "conflict")
		copied, err := env.acme.VFS().FileByPath("/" + env.rootDirName + "/Meetings/conflict (2).pdf")
		require.NoError(t, err)
		requireUpdated(t, copied.ID(), betty)
	})
}
