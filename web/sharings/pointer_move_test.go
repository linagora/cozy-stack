package sharings_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/web/files"
	"github.com/cozy/cozy-stack/web/sharings"
	"github.com/gavv/httpexpect/v2"
	"github.com/stretchr/testify/require"
)

type movedEvent struct {
	Type string `json:"type"`
	Data struct {
		ID     string `json:"id"`
		DirID  string `json:"dir_id"`
		By     string `json:"by"`
		Author *struct {
			Instance string `json:"instance"`
			Email    string `json:"email"`
		} `json:"author"`
		From *struct {
			ID       string `json:"id"`
			DirID    string `json:"dir_id"`
			Instance string `json:"instance"`
		} `json:"from"`
	} `json:"data"`
}

func movedEventsOf(t *testing.T, inst *instance.Instance, id string) []movedEvent {
	t.Helper()
	jobs, err := job.GetAllJobs(inst)
	require.NoError(t, err)
	var events []movedEvent
	for _, j := range jobs {
		var event movedEvent
		if j.WorkerType == "pointer-events" && json.Unmarshal(j.Message, &event) == nil &&
			event.Type == "com.twake.drive.file.moved.v1" && event.Data.ID == id {
			events = append(events, event)
		}
	}
	return events
}

func withPointerCommands(t *testing.T, on bool) {
	t.Helper()
	conf := config.GetConfig()
	was := conf.PointerCommands
	conf.PointerCommands = on
	t.Cleanup(func() { conf.PointerCommands = was })
}

func makePointer(t *testing.T, inst *instance.Instance, id, externalID string) {
	t.Helper()
	doc, err := inst.VFS().FileByID(id)
	require.NoError(t, err)
	doc.Pointer = &vfs.Pointer{ExternalID: externalID, Role: "owner"}
	require.NoError(t, couchdb.UpdateDoc(inst, doc))
}

func postDriveMove(t *testing.T, e *httpexpect.Expect, token string, source, dest map[string]string) {
	t.Helper()
	e.POST("/sharings/drives/move").
		WithHeader("Authorization", "Bearer "+token).
		WithJSON(map[string]interface{}{"source": source, "dest": dest}).
		Expect().Status(201)
}

func with(side map[string]string, key, value string) map[string]string {
	out := map[string]string{key: value}
	for k, v := range side {
		out[k] = v
	}
	return out
}

// The owner moves a pointer of her personal space into her shared drive,
// inside it, then out of it: each move to another folder pushes the job of
// its event, which tells the app of the document when the drive changes
// (decided by the job, see model/pointer), so that the members of the drive
// get the document, then lose it.
func TestAPointerMovedIntoADriveIsTold(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	env := setupSharedDrivesEnv(t)
	eA, _, _ := env.createClients(t)
	const mime = "application/vnd.twake.docs"
	personalDirID := createRootDirectory(t, eA, "Personal plans", env.acmeToken)
	id := createFileWithMime(t, eA, personalDirID, "Plan.docs-note", env.acmeToken, mime)
	makePointer(t, env.acme, id, "moved-doc")

	// A token of the person, as Drive has: the move is hers, as the owner.
	person := desktopToken(t, env.acme)
	move := func(source, dest map[string]string) { postDriveMove(t, eA, person, source, dest) }
	inDrive := map[string]string{"instance": "https://" + env.acme.Domain, "sharing_id": env.firstSharingID}

	// Without the pointer commands, the app cannot answer: nothing is told.
	withPointerCommands(t, false)
	move(map[string]string{"file_id": id}, with(inDrive, "dir_id", env.productDirID))
	move(with(inDrive, "file_id", id), map[string]string{"dir_id": personalDirID})
	require.Empty(t, movedEventsOf(t, env.acme, id), "off with pointers.commands")
	withPointerCommands(t, true)

	move(map[string]string{"file_id": id}, with(inDrive, "dir_id", env.productDirID))
	events := movedEventsOf(t, env.acme, id)
	require.Len(t, events, 1, "the move into the drive")
	require.Equal(t, env.productDirID, events[0].Data.DirID)
	require.Equal(t, "owner", events[0].Data.By)
	require.NotNil(t, events[0].Data.From)
	require.Equal(t, id, events[0].Data.From.ID)
	require.Equal(t, personalDirID, events[0].Data.From.DirID)

	move(with(inDrive, "file_id", id), with(inDrive, "dir_id", env.meetingsDirID))
	before, err := env.acme.VFS().FileByID(id)
	require.NoError(t, err)
	move(with(inDrive, "file_id", id), map[string]string{"dir_id": personalDirID})
	// Dated as the other routes do: the stack tells a gesture of the person
	// from its own writes by it.
	after, err := env.acme.VFS().FileByID(id)
	require.NoError(t, err)
	require.True(t, after.CozyMetadata.UpdatedAt.After(before.CozyMetadata.UpdatedAt))
	from := map[string]bool{}
	for _, event := range movedEventsOf(t, env.acme, id) {
		from[event.Data.From.DirID+">"+event.Data.DirID] = true
	}
	require.Equal(t, map[string]bool{
		personalDirID + ">" + env.productDirID:     true,
		env.productDirID + ">" + env.meetingsDirID: true,
		env.meetingsDirID + ">" + personalDirID:    true,
	}, from)
}

// A member moves a pointer between two drives of the same owner, from her
// own instance: the event names her as the author, as the app needs it to
// check her right on the document.
func TestAPointerMovedByAMemberNamesHer(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	env := setupSharedDrivesEnv(t)
	withPointerCommands(t, true)
	eA, eB, _ := env.createClients(t)
	otherDriveID := createAcceptedSharedDriveForRecipient(t, env,
		RecipientInfo{Name: "Betty", Email: "betty@example.net"}, env.betty, env.tsB.URL)
	other, err := sharing.FindSharing(env.acme, otherDriveID)
	require.NoError(t, err)
	otherRootID, err := other.DriveRootID()
	require.NoError(t, err)
	id := createFileWithMime(t, eA, env.productDirID, "Shared.docs-note", env.acmeToken, "application/vnd.twake.docs")
	makePointer(t, env.acme, id, "member-moved-doc")

	acme := "https://" + env.acme.Domain
	postDriveMove(t, eB, desktopToken(t, env.betty),
		map[string]string{"instance": acme, "sharing_id": env.firstSharingID, "file_id": id},
		map[string]string{"instance": acme, "sharing_id": otherDriveID, "dir_id": otherRootID})

	events := movedEventsOf(t, env.acme, id)
	require.Len(t, events, 1)
	require.Equal(t, otherRootID, events[0].Data.DirID)
	require.Equal(t, env.productDirID, events[0].Data.From.DirID)
	require.Equal(t, "member", events[0].Data.By)
	require.NotNil(t, events[0].Data.Author)
	betty := findSharingMemberByEmail(t, env.acme, otherDriveID, "betty@example.net")
	require.Equal(t, betty.InstanceHost(), events[0].Data.Author.Instance)
	require.Equal(t, "betty@example.net", events[0].Data.Author.Email)
}

// A member moves a pointer of her personal space into the drive of another
// instance of the stack: the file there takes the identity of the document,
// and its event names the instance it came from, so that the app gives the
// document to the drive. A copy takes no identity.
func TestAPointerMovedFromAnotherInstanceIsTold(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	env := setupSharedDrivesEnv(t)
	withPointerCommands(t, true)
	_, eB, _ := env.createClients(t)
	const mime = "application/vnd.twake.docs"
	id := createFileWithMime(t, eB, "", "Mine.docs-note", env.bettyToken, mime)
	makePointer(t, env.betty, id, "across-doc")
	copied := createFileWithMime(t, eB, "", "Copied.docs-note", env.bettyToken, mime)
	makePointer(t, env.betty, copied, "copied-doc")
	person := desktopToken(t, env.betty)
	dest := map[string]string{"instance": "https://" + env.acme.Domain, "sharing_id": env.firstSharingID, "dir_id": env.productDirID}

	movedID := eB.POST("/sharings/drives/move").
		WithHeader("Authorization", "Bearer "+person).
		WithJSON(map[string]interface{}{"source": map[string]string{"file_id": id}, "dest": dest}).
		Expect().Status(201).JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object().Path("$.data.id").String().Raw()
	moved, err := env.acme.VFS().FileByID(movedID)
	require.NoError(t, err)
	require.NotNil(t, moved.Pointer)
	require.Equal(t, "across-doc", moved.Pointer.ExternalID)

	events := movedEventsOf(t, env.acme, movedID)
	require.Len(t, events, 1)
	require.Equal(t, env.productDirID, events[0].Data.DirID)
	require.Equal(t, id, events[0].Data.From.ID)
	require.Equal(t, env.betty.Domain, events[0].Data.From.Instance)
	require.Equal(t, consts.RootDirID, events[0].Data.From.DirID)
	require.Equal(t, "member", events[0].Data.By)
	require.NotNil(t, events[0].Data.Author)
	require.Equal(t, "betty@example.net", events[0].Data.Author.Email)
	jobs, err := job.GetAllJobs(env.betty)
	require.NoError(t, err)
	for _, j := range jobs {
		require.NotEqual(t, "pointer-events", j.WorkerType, "the source tells nothing, as a trash would")
	}
	var kept couchdb.JSONDoc
	require.NoError(t, couchdb.GetDoc(env.betty, consts.PointerSyncs, "moved-out:"+mime+":"+consts.RootDirID+":across-doc", &kept),
		"the folder left is kept for a move back")

	copyID := eB.POST("/sharings/drives/move").
		WithHeader("Authorization", "Bearer "+person).
		WithJSON(map[string]interface{}{"source": map[string]string{"file_id": copied}, "dest": dest, "copy": true}).
		Expect().Status(201).JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object().Path("$.data.id").String().Raw()
	copy, err := env.acme.VFS().FileByID(copyID)
	require.NoError(t, err)
	require.NotNil(t, copy.Pointer)
	require.Equal(t, "copied-doc", copy.Pointer.CopyOf, "a copy waits for its own document")
}

// A file the move cannot destroy stays where it was, alone with its
// identity.
func TestAMoveThatCannotDestroyTheSourceLeavesNoCopy(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	env := setupSharedDrivesEnv(t)
	withPointerCommands(t, true)
	_, eB, _ := env.createClients(t)
	const mime = "application/vnd.twake.docs"
	id := createFileWithMime(t, eB, "", "Stuck.docs-note", env.bettyToken, mime)
	makePointer(t, env.betty, id, "stuck-doc")
	prev := sharings.DestroySource
	sharings.DestroySource = func(vfs.VFS, *vfs.FileDoc) error { return files.WrapVfsError(vfs.ErrConflict) }
	t.Cleanup(func() { sharings.DestroySource = prev })

	eB.POST("/sharings/drives/move").
		WithHeader("Authorization", "Bearer "+desktopToken(t, env.betty)).
		WithJSON(map[string]interface{}{"source": map[string]string{"file_id": id},
			"dest": map[string]string{"instance": "https://" + env.acme.Domain, "sharing_id": env.firstSharingID, "dir_id": env.productDirID}}).
		Expect().Status(409)

	src, err := env.betty.VFS().FileByID(id)
	require.NoError(t, err)
	require.Equal(t, "stuck-doc", src.Pointer.ExternalID)
	dir, err := env.acme.VFS().DirByID(env.productDirID)
	require.NoError(t, err)
	_, err = env.acme.VFS().FileByPath(dir.Fullpath + "/Stuck.docs-note")
	require.ErrorIs(t, err, os.ErrNotExist, "no copy with its identity")

	// A destroy that fails half done: the copy is the only one left, it stays.
	gone := createFileWithMime(t, eB, "", "Gone.docs-note", env.bettyToken, mime)
	makePointer(t, env.betty, gone, "gone-doc")
	sharings.DestroySource = func(fs vfs.VFS, file *vfs.FileDoc) error {
		require.NoError(t, fs.DestroyFile(file))
		return files.WrapVfsError(vfs.ErrConflict)
	}
	eB.POST("/sharings/drives/move").
		WithHeader("Authorization", "Bearer "+desktopToken(t, env.betty)).
		WithJSON(map[string]interface{}{"source": map[string]string{"file_id": gone},
			"dest": map[string]string{"instance": "https://" + env.acme.Domain, "sharing_id": env.firstSharingID, "dir_id": env.productDirID}}).
		Expect().Status(409)
	_, err = env.betty.VFS().FileByID(gone)
	require.ErrorIs(t, err, os.ErrNotExist)
	kept, err := env.acme.VFS().FileByPath(dir.Fullpath + "/Gone.docs-note")
	require.NoError(t, err, "the copy stays")
	require.Equal(t, "gone-doc", kept.Pointer.ExternalID)
}
