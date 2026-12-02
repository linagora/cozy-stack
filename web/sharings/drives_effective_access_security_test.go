package sharings_test

import (
	"net/http"
	"testing"

	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/gavv/httpexpect/v2"
	"github.com/stretchr/testify/require"
)

func TestSharedDriveWritableOpenSharecodeCannotWriteOutsideEffectiveScope(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, _, eD := env.createClients(t)

	// Dave can read D1 and write only inside its nested D2 scope.
	d1ID, d1RootID, _ := createSharedDrive(t, DriveCreationMethodFromFolder,
		env.acme, env.acmeToken, env.tsA.URL, "Open scope D1", "d1",
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: true}})
	writableDirID := createDirectory(t, eA, d1RootID, "Writable", env.acmeToken)
	rootOnlyFileID := createFile(t, eA, d1RootID, "read-only.txt", env.acmeToken)
	d2ID := createDriveOnFolder(t, eA, env.acme, writableDirID, env.acmeToken,
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: false}})

	noteID := eA.POST("/sharings/drives/"+d1ID+"/notes").
		WithHeader("Authorization", "Bearer "+env.acmeToken).
		WithHeader("Content-Type", "application/json").
		WithBytes([]byte(`{
			"data": {
				"type": "io.cozy.notes.documents",
				"attributes": {
					"title": "Writable note",
					"dir_id": "` + writableDirID + `",
					"schema": {
						"nodes": [
							["doc", {"content": "block+"}],
							["paragraph", {"content": "inline*", "group": "block"}],
							["text", {"group": "inline"}]
						],
						"marks": [],
						"topNode": "doc"
					}
				}
			}
		}`)).
		Expect().Status(http.StatusCreated).
		JSON(httpexpect.ContentOpts{MediaType: jsonAPIContentType}).
		Object().Path("$.data.id").String().NotEmpty().Raw()

	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, d1ID)
	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, d2ID)

	sharecode := eD.GET("/sharings/drives/"+d1ID+"/notes/"+noteID+"/open").
		WithHeader("Authorization", "Bearer "+env.daveToken).
		Expect().Status(http.StatusOK).
		JSON(httpexpect.ContentOpts{MediaType: jsonAPIContentType}).
		Object().Path("$.data.attributes.sharecode").String().NotEmpty().Raw()

	// The writable sharecode for the nested note must not grant write access
	// to a sibling where Dave only has D1's read-only access.
	eA.PUT("/files/"+rootOnlyFileID).
		WithHeader("Authorization", "Bearer "+sharecode).
		WithHeader("Content-Type", "text/plain").
		WithBytes([]byte("must not be writable")).
		Expect().Status(http.StatusForbidden)
}

func TestSharedDrivePendingNestedMemberDoesNotGrantEffectiveWrite(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, _, eD := env.createClients(t)

	// Dave accepted read-only D1, but has not accepted the writable nested D2.
	d1ID, d1RootID, _ := createSharedDrive(t, DriveCreationMethodFromFolder,
		env.acme, env.acmeToken, env.tsA.URL, "Pending member D1", "d1",
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: true}})
	writableDirID := createDirectory(t, eA, d1RootID, "Pending writable", env.acmeToken)
	nestedFileID := createFile(t, eA, writableDirID, "pending.txt", env.acmeToken)
	createDriveOnFolder(t, eA, env.acme, writableDirID, env.acmeToken,
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: false}})
	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, d1ID)

	eD.PATCH("/sharings/drives/"+d1ID+"/"+nestedFileID).
		WithHeader("Authorization", "Bearer "+env.daveToken).
		WithHeader("Content-Type", jsonAPIContentType).
		WithBytes([]byte(`{"data":{"type":"io.cozy.files","id":"` + nestedFileID + `","attributes":{"name":"must-not-change.txt"}}}`)).
		Expect().Status(http.StatusForbidden)
}

func TestSharedDriveOpenSharecodeStaysInTheDriveOfTheToken(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, _, eD := env.createClients(t)

	// Dave is found by his email, which is not verified, as a writer of
	// another sharing on the folder that encloses his read-only drive.
	outerRootID := createRootDirectory(t, eA, "Outer sharing", env.acmeToken)
	outerFileID := createFile(t, eA, outerRootID, "outer.txt", env.acmeToken)
	innerDirID := createDirectory(t, eA, outerRootID, "Inner", env.acmeToken)
	outer := createTestSharing(t, env.acme, outerRootID, true)
	outer.Members[1].Email = "dave@example.net"
	require.NoError(t, couchdb.UpdateDoc(env.acme, outer))
	innerID := createDriveOnFolder(t, eA, env.acme, innerDirID, env.acmeToken,
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: true}})
	noteID := createNoteInDrive(t, eA, innerID, innerDirID, "Inner note", env.acmeToken)
	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, innerID)

	sharecode := openSharecode(t, eD, "/sharings/drives/"+innerID+"/notes/"+noteID+"/open", env.daveToken)
	require.Equal(t, "share-preview", permissionTypeOf(t, eA, sharecode))
	eA.PUT("/files/"+outerFileID).
		WithHeader("Authorization", "Bearer "+sharecode).
		WithHeader("Content-Type", "text/plain").
		WithBytes([]byte("must not be writable")).
		Expect().Status(http.StatusForbidden)
}

func TestSharedDriveOpenSharecodeIsNotTheTokenOfAnotherMember(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, eB, _ := env.createClients(t)

	// Dave can write and is listed before Betty, who is read-only.
	driveID, rootID, _ := createSharedDrive(t, DriveCreationMethodFromFolder,
		env.acme, env.acmeToken, env.tsA.URL, "Two members", "two",
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net"}, {Name: "Betty", Email: "betty@example.net", ReadOnly: true}})
	noteID := createNoteInDrive(t, eA, driveID, rootID, "Shared note", env.acmeToken)
	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, driveID)
	acceptSharedDrive(t, env.acme, env.betty, "Betty", env.tsA.URL, env.tsB.URL, driveID)

	// Betty gives the address of Dave, as moved does without checking it.
	s, err := sharing.FindSharing(env.acme, driveID)
	require.NoError(t, err)
	require.Equal(t, "dave@example.net", s.Members[1].Email)
	require.Equal(t, "betty@example.net", s.Members[2].Email)
	s.Members[2].Instance = s.Members[1].Instance
	require.NoError(t, couchdb.UpdateDoc(env.acme, s))

	sharecode := openSharecode(t, eB, "/sharings/drives/"+driveID+"/notes/"+noteID+"/open", env.bettyToken)
	require.Equal(t, "share-preview", permissionTypeOf(t, eA, sharecode))
}

func TestSharedDriveMemberCannotChangeTheirAddress(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, _, _ := env.createClients(t)

	// The address is not verified, and the owner finds the member in the
	// other sharings with it.
	onBetty, err := sharing.FindSharing(env.betty, env.firstSharingID)
	require.NoError(t, err)
	before, err := sharing.FindSharing(env.acme, env.firstSharingID)
	require.NoError(t, err)

	eA.POST("/sharings/"+env.firstSharingID+"/recipients/self/moved").
		WithHeader("Authorization", "Bearer "+onBetty.Credentials[0].AccessToken.AccessToken).
		WithHeader("Content-Type", "application/vnd.api+json").
		WithBytes([]byte(`{"data":{"type":"io.cozy.sharings.moved","id":"` + env.firstSharingID + `","attributes":{"new_instance":"https://alice.example.net","access_token":"xxx","refresh_token":"xxx"}}}`)).
		Expect().Status(http.StatusForbidden)

	after, err := sharing.FindSharing(env.acme, env.firstSharingID)
	require.NoError(t, err)
	require.Equal(t, before.Members[1].Instance, after.Members[1].Instance)
}
