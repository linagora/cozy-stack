package sharings_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/web/sharings"
	"github.com/gavv/httpexpect/v2"
	"github.com/stretchr/testify/require"
)

type copiedEvent struct {
	Type string `json:"type"`
	Data struct {
		ID       string            `json:"id"`
		By       string            `json:"by"`
		Metadata map[string]string `json:"metadata"`
		Author   *struct {
			Email string `json:"email"`
		} `json:"author"`
	} `json:"data"`
}

func copiedEventsOf(t *testing.T, inst *instance.Instance, id string) []copiedEvent {
	t.Helper()
	jobs, err := job.GetAllJobs(inst)
	require.NoError(t, err)
	var events []copiedEvent
	for _, j := range jobs {
		var event copiedEvent
		if j.WorkerType == "pointer-events" && json.Unmarshal(j.Message, &event) == nil &&
			event.Type == "com.twake.drive.file.copied.v1" && event.Data.ID == id {
			events = append(events, event)
		}
	}
	return events
}

// A copy of a pointer waits for its own document: it keeps the document
// copied, marked as the origin of the copy, and file.copied tells the app.
func TestACopiedPointerWaitsForItsDocument(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	env := setupSharedDrivesEnv(t)
	withPointerCommands(t, true)
	_, eB, _ := env.createClients(t)
	const mime = "application/vnd.twake.docs"
	id := createFileWithMime(t, eB, "", "Plan.docs-note", env.bettyToken, mime)
	makePointer(t, env.betty, id, "copied-doc")
	person := desktopToken(t, env.betty)

	copyID := eB.POST("/files/"+id+"/copy").
		WithHeader("Authorization", "Bearer "+person).
		Expect().Status(201).JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object().Path("$.data.id").String().Raw()
	copied, err := env.betty.VFS().FileByID(copyID)
	require.NoError(t, err)
	require.NotNil(t, copied.Pointer)
	require.Equal(t, "copied-doc", copied.Pointer.ExternalID)
	require.Equal(t, "copied-doc", copied.Pointer.CopyOf)
	require.Equal(t, mime, copied.Mime)
	events := copiedEventsOf(t, env.betty, copyID)
	require.Len(t, events, 1)
	require.Equal(t, "copied-doc", events[0].Data.Metadata["externalCopyOf"])
	require.Equal(t, "owner", events[0].Data.By)

	// To a drive of another instance, through the move route.
	dest := map[string]string{"instance": "https://" + env.acme.Domain, "sharing_id": env.firstSharingID, "dir_id": env.productDirID}
	acrossID := eB.POST("/sharings/drives/move").
		WithHeader("Authorization", "Bearer "+person).
		WithJSON(map[string]interface{}{"source": map[string]string{"file_id": id}, "dest": dest, "copy": true}).
		Expect().Status(201).JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object().Path("$.data.id").String().Raw()
	across, err := env.acme.VFS().FileByID(acrossID)
	require.NoError(t, err)
	require.NotNil(t, across.Pointer)
	require.Equal(t, "copied-doc", across.Pointer.CopyOf)
	require.Equal(t, mime, across.Mime)
	events = copiedEventsOf(t, env.acme, acrossID)
	require.Len(t, events, 1)
	require.Equal(t, "member", events[0].Data.By)
	require.NotNil(t, events[0].Data.Author)

	// The source keeps its own identity.
	src, err := env.betty.VFS().FileByID(id)
	require.NoError(t, err)
	require.Empty(t, src.Pointer.CopyOf)

	// In a drive, by a member, through the routes of the drive.
	eA, _, _ := env.createClients(t)
	inDrive := createFileWithMime(t, eA, env.productDirID, "Team.docs-note", env.acmeToken, mime)
	makePointer(t, env.acme, inDrive, "team-doc")
	memberCopyID := eB.POST("/sharings/drives/"+env.firstSharingID+"/"+inDrive+"/copy").
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		Expect().Status(201).JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object().Path("$.data.id").String().Raw()
	memberCopy, err := env.acme.VFS().FileByID(memberCopyID)
	require.NoError(t, err)
	require.Equal(t, "team-doc", memberCopy.Pointer.CopyOf)
	events = copiedEventsOf(t, env.acme, memberCopyID)
	require.Len(t, events, 1)
	require.Equal(t, "member", events[0].Data.By)

	// Out of the drive, to the personal space of the member, through the
	// move route: no drive gives an origin, the person does.
	personalID := eB.POST("/sharings/drives/move").
		WithHeader("Authorization", "Bearer "+person).
		WithJSON(map[string]interface{}{"copy": true,
			"source": map[string]string{"instance": "https://" + env.acme.Domain, "sharing_id": env.firstSharingID, "file_id": inDrive},
			"dest":   map[string]string{"dir_id": "io.cozy.files.root-dir"}}).
		Expect().Status(201).JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object().Path("$.data.id").String().Raw()
	personal, err := env.betty.VFS().FileByID(personalID)
	require.NoError(t, err)
	require.Equal(t, "team-doc", personal.Pointer.CopyOf)
	events = copiedEventsOf(t, env.betty, personalID)
	require.Len(t, events, 1)
	require.Equal(t, "owner", events[0].Data.By)
}

// A copy of a pointer to a drive of another instance whose member cannot be
// found fails: told as made by the owner, the app would make the copy for
// them. A copy without pointer is made, untold.
func TestACopyWhoseMemberCannotBeFoundFails(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	env := setupSharedDrivesEnv(t)
	withPointerCommands(t, true)
	_, eB, _ := env.createClients(t)
	id := createFileWithMime(t, eB, "", "Lost.docs-note", env.bettyToken, "application/vnd.twake.docs")
	makePointer(t, env.betty, id, "lost-doc")
	pdf := createFileWithMime(t, eB, "", "Lost.pdf", env.bettyToken, "application/pdf")
	folder := eB.POST("/files/").
		WithQuery("Name", "Lost").WithQuery("Type", "directory").
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		Expect().Status(201).JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object().Path("$.data.id").String().Raw()
	inFolder := createFileWithMime(t, eB, folder, "Inside.docs-note", env.bettyToken, "application/vnd.twake.docs")
	makePointer(t, env.betty, inFolder, "inside-doc")
	sharings.FailDriveMemberLookup(t)

	person := desktopToken(t, env.betty)
	dest := map[string]string{"instance": "https://" + env.acme.Domain, "sharing_id": env.firstSharingID, "dir_id": env.productDirID}
	copyTo := func(source map[string]string) *httpexpect.Response {
		return eB.POST("/sharings/drives/move").
			WithHeader("Authorization", "Bearer "+person).
			WithJSON(map[string]interface{}{"source": source, "dest": dest, "copy": true}).
			Expect()
	}
	copyTo(map[string]string{"file_id": id}).Status(500)
	copyTo(map[string]string{"dir_id": folder}).Status(500)
	copyTo(map[string]string{"file_id": pdf}).Status(201)

	dir, err := env.acme.VFS().DirByID(env.productDirID)
	require.NoError(t, err)
	_, err = env.acme.VFS().FileByPath(dir.Fullpath + "/Lost.docs-note")
	require.ErrorIs(t, err, os.ErrNotExist, "no pointer copied")
	_, err = env.acme.VFS().DirByPath(dir.Fullpath + "/Lost")
	require.ErrorIs(t, err, os.ErrNotExist, "no folder holding a pointer copied")
	_, err = env.acme.VFS().FileByPath(dir.Fullpath + "/Lost.pdf")
	require.NoError(t, err, "a file without pointer is copied")
}

// Without pointers.commands, no app takes a copy in: it is a plain file.
func TestACopiedPointerWithoutCommandsIsAPlainFile(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	env := setupSharedDrivesEnv(t)
	withPointerCommands(t, false)
	_, eB, _ := env.createClients(t)
	id := createFileWithMime(t, eB, "", "Plan.docs-note", env.bettyToken, "application/vnd.twake.docs")
	makePointer(t, env.betty, id, "plain-doc")
	copyID := eB.POST("/files/"+id+"/copy").
		WithHeader("Authorization", "Bearer "+desktopToken(t, env.betty)).
		Expect().Status(201).JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object().Path("$.data.id").String().Raw()
	copied, err := env.betty.VFS().FileByID(copyID)
	require.NoError(t, err)
	require.Nil(t, copied.Pointer)
	require.Empty(t, copiedEventsOf(t, env.betty, copyID))
}

// A folder moved to another instance is no copy: its pointers make no copy
// in the app. A folder copied is.
func TestAFolderMovedAcrossInstancesMakesNoCopy(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	env := setupSharedDrivesEnv(t)
	withPointerCommands(t, true)
	_, eB, _ := env.createClients(t)
	dirID := eB.POST("/files/").
		WithQuery("Name", "Folder").WithQuery("Type", "directory").
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		Expect().Status(201).JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object().Path("$.data.id").String().Raw()
	id := createFileWithMime(t, eB, dirID, "Plan.docs-note", env.bettyToken, "application/vnd.twake.docs")
	makePointer(t, env.betty, id, "folder-doc")

	eB.POST("/sharings/drives/move").
		WithHeader("Authorization", "Bearer "+desktopToken(t, env.betty)).
		WithJSON(map[string]interface{}{"source": map[string]string{"dir_id": dirID},
			"dest": map[string]string{"instance": "https://" + env.acme.Domain, "sharing_id": env.firstSharingID, "dir_id": env.productDirID}}).
		Expect().Status(201)
	jobs, err := job.GetAllJobs(env.acme)
	require.NoError(t, err)
	for _, j := range jobs {
		var event copiedEvent
		if j.WorkerType == "pointer-events" && json.Unmarshal(j.Message, &event) == nil {
			require.NotEqual(t, "com.twake.drive.file.copied.v1", event.Type)
		}
	}
	dir, err := env.acme.VFS().DirByID(env.productDirID)
	require.NoError(t, err)
	moved, err := env.acme.VFS().FileByPath(dir.Fullpath + "/Folder/Plan.docs-note")
	require.NoError(t, err)
	require.NotNil(t, moved.Pointer, "a pointer moved keeps the identity of its document")
	require.Equal(t, "folder-doc", moved.Pointer.ExternalID)
	require.Empty(t, moved.Pointer.CopyOf)

	// A folder copied makes a copy of each of its pointers.
	again := eB.POST("/files/").
		WithQuery("Name", "Copied").WithQuery("Type", "directory").
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		Expect().Status(201).JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object().Path("$.data.id").String().Raw()
	inside := createFileWithMime(t, eB, again, "Inside.docs-note", env.bettyToken, "application/vnd.twake.docs")
	makePointer(t, env.betty, inside, "inside-doc")
	eB.POST("/sharings/drives/move").
		WithHeader("Authorization", "Bearer "+desktopToken(t, env.betty)).
		WithJSON(map[string]interface{}{"source": map[string]string{"dir_id": again}, "copy": true,
			"dest": map[string]string{"instance": "https://" + env.acme.Domain, "sharing_id": env.firstSharingID, "dir_id": env.productDirID}}).
		Expect().Status(201)
	copied, err := env.acme.VFS().FileByPath(dir.Fullpath + "/Copied/Inside.docs-note")
	require.NoError(t, err)
	require.NotNil(t, copied.Pointer)
	require.Equal(t, "inside-doc", copied.Pointer.CopyOf)
	require.Len(t, copiedEventsOf(t, env.acme, copied.ID()), 1)
}
