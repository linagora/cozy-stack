package sharings_test

import (
	"bytes"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/cozy/cozy-stack/client"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/web/sharings"
	"github.com/stretchr/testify/require"
)

type hookRoundTripper struct {
	base   http.RoundTripper
	onResp func(req *http.Request, resp *http.Response)
}

func (h *hookRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := h.base.RoundTrip(req)
	if err == nil && h.onResp != nil {
		h.onResp(req, resp)
	}
	return resp, err
}

func updateFileContentErr(inst *instance.Instance, fileID, newContent string) (*vfs.FileDoc, error) {
	fs := inst.VFS()
	oldDoc, err := fs.FileByID(fileID)
	if err != nil {
		return nil, err
	}

	newDoc := oldDoc.Clone().(*vfs.FileDoc)
	newDoc.ByteSize = int64(len(newContent))
	newDoc.MD5Sum = nil
	fd, err := fs.CreateFile(newDoc, oldDoc)
	if err != nil {
		return nil, err
	}
	if _, err = fd.Write([]byte(newContent)); err != nil {
		_ = fd.Close()
		return nil, err
	}
	if err = fd.Close(); err != nil {
		return nil, err
	}

	return fs.FileByID(fileID)
}

func updateFileContent(t *testing.T, inst *instance.Instance, fileID, newContent string) *vfs.FileDoc {
	t.Helper()
	updated, err := updateFileContentErr(inst, fileID, newContent)
	require.NoError(t, err)
	return updated
}

func forceCrossStackWithHook(t *testing.T, baseURL string, onResp func(req *http.Request, resp *http.Response)) func() {
	t.Helper()
	prevLocal := sharings.LocalInstanceFromURL
	prevClient := sharings.NewRemoteClient
	u, _ := url.Parse(baseURL)
	baseFactory := mockAcmeClient(u)
	sharings.LocalInstanceFromURL = func(rawURL string) *instance.Instance {
		return nil
	}
	sharings.NewRemoteClient = func(targetURL *url.URL, bearer string) *client.Client {
		c := baseFactory(targetURL, bearer)
		c.Transport = &hookRoundTripper{
			base:   c.Transport,
			onResp: onResp,
		}
		return c
	}
	return func() {
		sharings.LocalInstanceFromURL = prevLocal
		sharings.NewRemoteClient = prevClient
	}
}

func TestSharedDrivesMoveConcurrentChanges(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)

	t.Run("MoveDirFromSharedDrive_ConcurrentAddAndModifyPreserved", func(t *testing.T) {
		eA, eB, _ := env.createClients(t)

		projectDirID := createDirectory(t, eA, env.firstRootDirID, "ProjectFromShared", env.acmeToken)
		budgetID := createFile(t, eA, projectDirID, "budget.ods", env.acmeToken)
		otherID := createFile(t, eA, projectDirID, "other.txt", env.acmeToken)
		otherDoc, err := env.acme.VFS().FileByID(otherID)
		require.NoError(t, err)
		destDirID := createRootDirectory(t, eB, "DestFromShared", env.bettyToken)

		var once sync.Once
		var notesID string
		var hookErr error
		cleanup := forceCrossStackWithHook(t, env.tsA.URL, func(req *http.Request, resp *http.Response) {
			if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/download/"+budgetID) {
				once.Do(func() {
					notesID = createFile(t, eA, projectDirID, "notes.txt", env.acmeToken)
					_, err := updateFileContentErr(env.acme, budgetID, "updated-budget")
					if err != nil {
						hookErr = err
					}
				})
			}
		})
		defer cleanup()

		respObj := postMove(t, eB, env.bettyToken, `{
			"source": {
				"instance": "https://`+env.acme.Domain+`",
				"sharing_id": "`+env.firstSharingID+`",
				"dir_id": "`+projectDirID+`"
			},
			"dest": {
				"dir_id": "`+destDirID+`"
			}
		}`)
		movedDirID := assertDirectoryResponse(t, respObj, "ProjectFromShared", destDirID)
		require.NoError(t, hookErr)

		// Destination has the copied files (old budget + other), not notes.txt
		movedDir, err := env.betty.VFS().DirByID(movedDirID)
		require.NoError(t, err)
		copiedBudget, err := env.betty.VFS().FileByPath(movedDir.Fullpath + "/budget.ods")
		require.NoError(t, err)
		require.Equal(t, int64(len("foo")), copiedBudget.ByteSize)
		_, err = env.betty.VFS().FileByPath(movedDir.Fullpath + "/other.txt")
		require.NoError(t, err)
		_, err = env.betty.VFS().FileByPath(movedDir.Fullpath + "/notes.txt")
		require.Error(t, err)

		// Source still has Project, notes.txt, and updated budget.ods, while other.txt was moved
		verifyDirectoryExists(t, env.acme, projectDirID, "ProjectFromShared", env.firstRootDirID)
		verifyFileExists(t, env.acme, notesID, "notes.txt", projectDirID, "foo")
		verifyFileExists(t, env.acme, budgetID, "budget.ods", projectDirID, "updated-budget")
		verifyFileDeleted(t, env.acme, otherDoc)
	})

	t.Run("MoveFileFromSharedDrive_ConcurrentModifyPreserved", func(t *testing.T) {
		eA, eB, _ := env.createClients(t)

		budgetID := createFile(t, eA, env.meetingsDirID, "single-budget.ods", env.acmeToken)
		destDirID := createRootDirectory(t, eB, "DestSingleFile", env.bettyToken)

		var once sync.Once
		var hookErr error
		cleanup := forceCrossStackWithHook(t, env.tsA.URL, func(req *http.Request, resp *http.Response) {
			if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/download/"+budgetID) {
				once.Do(func() {
					_, err := updateFileContentErr(env.acme, budgetID, "updated-single-budget")
					if err != nil {
						hookErr = err
					}
				})
			}
		})
		defer cleanup()

		postMoveExpectStatus(t, eB, env.bettyToken, `{
			"source": {
				"instance": "https://`+env.acme.Domain+`",
				"sharing_id": "`+env.firstSharingID+`",
				"file_id": "`+budgetID+`"
			},
			"dest": {
				"dir_id": "`+destDirID+`"
			}
		}`, http.StatusPreconditionFailed)
		require.NoError(t, hookErr)

		// Modified source file must still exist with its new content
		verifyFileExists(t, env.acme, budgetID, "single-budget.ods", env.meetingsDirID, "updated-single-budget")
	})

	t.Run("MoveDirToSharedDrive_ConcurrentAddAndModifyPreserved", func(t *testing.T) {
		eA, eB, _ := env.createClients(t)

		projectDirID := createRootDirectory(t, eB, "ProjectToShared", env.bettyToken)
		budgetID := createFile(t, eB, projectDirID, "budget.ods", env.bettyToken)
		otherID := createFile(t, eB, projectDirID, "other.txt", env.bettyToken)
		otherDoc, err := env.betty.VFS().FileByID(otherID)
		require.NoError(t, err)
		destDirID := createDirectory(t, eA, env.firstRootDirID, "DestToShared", env.acmeToken)

		var once sync.Once
		var notesID string
		cleanup := forceCrossStackWithHook(t, env.tsA.URL, func(req *http.Request, resp *http.Response) {
			if req.Method == http.MethodPost && strings.Contains(req.URL.RawQuery, "Name=budget.ods") {
				once.Do(func() {
					notesID = createFile(t, eB, projectDirID, "notes.txt", env.bettyToken)
					updateFileContent(t, env.betty, budgetID, "updated-local-budget")
				})
			}
		})
		defer cleanup()

		respObj := postMove(t, eB, env.bettyToken, `{
			"source": {
				"dir_id": "`+projectDirID+`"
			},
			"dest": {
				"instance": "https://`+env.acme.Domain+`",
				"sharing_id": "`+env.firstSharingID+`",
				"dir_id": "`+destDirID+`"
			}
		}`)
		movedDirID := assertDirectoryResponse(t, respObj, "ProjectToShared", destDirID)

		// Destination has the copied files
		movedDir, err := env.acme.VFS().DirByID(movedDirID)
		require.NoError(t, err)
		copiedBudget, err := env.acme.VFS().FileByPath(movedDir.Fullpath + "/budget.ods")
		require.NoError(t, err)
		require.Equal(t, int64(len("foo")), copiedBudget.ByteSize)
		_, err = env.acme.VFS().FileByPath(movedDir.Fullpath + "/other.txt")
		require.NoError(t, err)

		// Source still has Project, notes.txt, and updated budget.ods, while other.txt was moved
		verifyDirectoryExists(t, env.betty, projectDirID, "ProjectToShared", consts.RootDirID)
		verifyFileExists(t, env.betty, notesID, "notes.txt", projectDirID, "foo")
		verifyFileExists(t, env.betty, budgetID, "budget.ods", projectDirID, "updated-local-budget")
		verifyFileDeleted(t, env.betty, otherDoc)
	})

	t.Run("MoveDirBetweenSharedDrives_ConcurrentAddAndModifyPreserved", func(t *testing.T) {
		eA, eB, _ := env.createClients(t)

		destDriveID, destRootDirID, _ := createSharedDrive(t, DriveCreationMethodLegacy,
			env.dave, env.daveToken, env.tsD.URL, "DaveDestDrive", "Destination drive",
			[]RecipientInfo{{Name: "Betty", Email: "betty@example.net"}})
		acceptSharedDrive(t, env.dave, env.betty, "Betty", env.tsD.URL, env.tsB.URL, destDriveID)

		projectDirID := createDirectory(t, eA, env.firstRootDirID, "ProjectBetween", env.acmeToken)
		budgetID := createFile(t, eA, projectDirID, "budget.ods", env.acmeToken)
		otherID := createFile(t, eA, projectDirID, "other.txt", env.acmeToken)
		otherDoc, err := env.acme.VFS().FileByID(otherID)
		require.NoError(t, err)

		var once sync.Once
		var notesID string
		prevLocal := sharings.LocalInstanceFromURL
		prevClient := sharings.NewRemoteClient
		uA, _ := url.Parse(env.tsA.URL)
		uD, _ := url.Parse(env.tsD.URL)
		factoryA := mockAcmeClient(uA)
		factoryD := mockAcmeClient(uD)
		sharings.LocalInstanceFromURL = func(rawURL string) *instance.Instance { return nil }
		sharings.NewRemoteClient = func(targetURL *url.URL, bearer string) *client.Client {
			var c *client.Client
			if targetURL.Hostname() == env.dave.Domain {
				c = factoryD(targetURL, bearer)
			} else {
				c = factoryA(targetURL, bearer)
			}
			c.Transport = &hookRoundTripper{
				base: c.Transport,
				onResp: func(req *http.Request, resp *http.Response) {
					if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/download/"+budgetID) {
						once.Do(func() {
							notesID = createFile(t, eA, projectDirID, "notes.txt", env.acmeToken)
							_, _ = updateFileContentErr(env.acme, budgetID, "updated-between-budget")
						})
					}
				},
			}
			return c
		}
		defer func() {
			sharings.LocalInstanceFromURL = prevLocal
			sharings.NewRemoteClient = prevClient
		}()

		respObj := postMove(t, eB, env.bettyToken, `{
			"source": {
				"instance": "https://`+env.acme.Domain+`",
				"sharing_id": "`+env.firstSharingID+`",
				"dir_id": "`+projectDirID+`"
			},
			"dest": {
				"instance": "https://`+env.dave.Domain+`",
				"sharing_id": "`+destDriveID+`",
				"dir_id": "`+destRootDirID+`"
			}
		}`)
		movedDirID := assertDirectoryResponse(t, respObj, "ProjectBetween", destRootDirID)

		// Destination has the copied files
		movedDir, err := env.dave.VFS().DirByID(movedDirID)
		require.NoError(t, err)
		_, err = env.dave.VFS().FileByPath(movedDir.Fullpath + "/budget.ods")
		require.NoError(t, err)
		_, err = env.dave.VFS().FileByPath(movedDir.Fullpath + "/other.txt")
		require.NoError(t, err)

		// Source still has Project, notes.txt, and updated budget.ods, while other.txt was moved
		verifyDirectoryExists(t, env.acme, projectDirID, "ProjectBetween", env.firstRootDirID)
		verifyFileExists(t, env.acme, notesID, "notes.txt", projectDirID, "foo")
		verifyFileExists(t, env.acme, budgetID, "budget.ods", projectDirID, "updated-between-budget")
		verifyFileDeleted(t, env.acme, otherDoc)
	})

	t.Run("DestroyFileWithStaleRevPreservesNewContent", func(t *testing.T) {
		eA, _, _ := env.createClients(t)
		fileID := createFile(t, eA, env.meetingsDirID, "stale-rev.txt", env.acmeToken)
		staleDoc, err := env.acme.VFS().FileByID(fileID)
		require.NoError(t, err)

		updateFileContent(t, env.acme, fileID, "new-content-preserved")

		err = env.acme.VFS().DestroyFile(staleDoc)
		require.Error(t, err)
		require.True(t, couchdb.IsConflictError(err))

		// Verify both metadata and file content on disk are intact
		latestDoc, err := env.acme.VFS().FileByID(fileID)
		require.NoError(t, err)
		f, err := env.acme.VFS().OpenFile(latestDoc)
		require.NoError(t, err)
		defer f.Close()
		var buf bytes.Buffer
		_, err = buf.ReadFrom(f)
		require.NoError(t, err)
		require.Equal(t, "new-content-preserved", buf.String())
	})
}
