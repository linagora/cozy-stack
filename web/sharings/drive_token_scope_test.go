package sharings_test

import (
	"net/http"
	"testing"

	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/stretchr/testify/require"
)

// The member's access on a shared drive does not widen the verbs of the app
// that makes the request.
func TestSharedDriveOperationsKeepToTheAppVerbs(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test")
	}
	env := setupSharedDrivesEnv(t)
	createOnly := generateAppToken(env.betty, "create-only", consts.Files, permission.POST)
	noPatch := generateAppToken(env.betty, "no-patch", consts.Files, permission.GET, permission.POST)
	dest := map[string]string{
		"instance":   "https://" + env.acme.Domain,
		"sharing_id": env.firstSharingID,
		"dir_id":     env.productDirID,
	}
	copiedTo := func(t *testing.T, name string) bool {
		exists, err := env.acme.VFS().DirChildExists(env.productDirID, name)
		require.NoError(t, err)
		return exists
	}

	t.Run("CopyToADriveNeedsRead", func(t *testing.T) {
		_, eB, _ := env.createClients(t)
		fileID := createFile(t, eB, "", "private-copy.txt", env.bettyToken)
		body := map[string]interface{}{"source": map[string]string{"file_id": fileID}, "dest": dest, "copy": true}

		eB.POST("/sharings/drives/move").WithHeader("Authorization", "Bearer "+createOnly).
			WithJSON(body).Expect().Status(http.StatusForbidden)
		require.False(t, copiedTo(t, "private-copy.txt"))

		eB.POST("/sharings/drives/move").WithHeader("Authorization", "Bearer "+noPatch).
			WithJSON(body).Expect().Status(http.StatusCreated)
		require.True(t, copiedTo(t, "private-copy.txt"))
	})

	t.Run("MoveToADriveNeedsPatch", func(t *testing.T) {
		_, eB, _ := env.createClients(t)
		fileID := createFile(t, eB, "", "private-move.txt", env.bettyToken)
		body := map[string]interface{}{"source": map[string]string{"file_id": fileID}, "dest": dest}

		eB.POST("/sharings/drives/move").WithHeader("Authorization", "Bearer "+noPatch).
			WithJSON(body).Expect().Status(http.StatusForbidden)
		verifyFileExists(t, env.betty, fileID, "private-move.txt", consts.RootDirID, "foo")
		require.False(t, copiedTo(t, "private-move.txt"))
	})

	t.Run("CopyInsideADriveNeedsRead", func(t *testing.T) {
		_, eB, _ := env.createClients(t)
		eB.POST("/sharings/drives/"+env.firstSharingID+"/"+env.checklistID+"/copy").
			WithQuery("Name", "Checklist leaked.txt").
			WithHeader("Authorization", "Bearer "+createOnly).
			WithBytes([]byte("")).
			Expect().Status(http.StatusForbidden)
		exists, err := env.acme.VFS().DirChildExists(env.meetingsDirID, "Checklist leaked.txt")
		require.NoError(t, err)
		require.False(t, exists)
	})

	t.Run("DownloadLinkNeedsRead", func(t *testing.T) {
		_, eB, _ := env.createClients(t)
		eB.POST("/sharings/drives/"+env.firstSharingID+"/downloads").
			WithQuery("Id", env.checklistID).
			WithHeader("Authorization", "Bearer "+createOnly).
			Expect().Status(http.StatusForbidden)
	})
}
