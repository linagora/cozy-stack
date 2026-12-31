package sharings_test

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/pointer"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/limits"
	"github.com/cozy/cozy-stack/web/files"
	"github.com/cozy/cozy-stack/web/sharings"
	"github.com/gavv/httpexpect/v2"
	"github.com/stretchr/testify/require"
)

type movedEvent struct {
	Type string `json:"type"`
	Data struct {
		ID        string `json:"id"`
		DirID     string `json:"dir_id"`
		DriveID   string `json:"drive_id"`
		By        string `json:"by"`
		UpdatedAt string `json:"updated_at"`
		Author    *struct {
			Instance string `json:"instance"`
			Email    string `json:"email"`
		} `json:"author"`
		From *struct {
			ID       string `json:"id"`
			DirID    string `json:"dir_id"`
			Instance string `json:"instance"`
			DriveID  string `json:"drive_id"`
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

func requireFolderMoveJob(t *testing.T, inst *instance.Instance, dirID string) {
	t.Helper()
	jobs, err := job.GetAllJobs(inst)
	require.NoError(t, err)
	var matches int
	for _, j := range jobs {
		if j.WorkerType != pointer.WorkerFolderMoves {
			continue
		}
		var msg struct {
			DirID string `json:"dir_id"`
		}
		require.NoError(t, j.Message.Unmarshal(&msg))
		if msg.DirID == dirID {
			matches++
		}
	}
	require.Equal(t, 1, matches, "folder move jobs for %s", dirID)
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

func withDocsSender(t *testing.T) {
	t.Helper()
	conf := config.GetConfig()
	senders := conf.PointerSenders
	conf.PointerSenders = []config.PointerSender{{User: "twake-docs", App: "docs-side-service", Mimes: []string{"application/vnd.twake.docs"}}}
	t.Cleanup(func() { conf.PointerSenders = senders })
}

func TestDriveCreationQueuesFolderMoveWhenInvitationFails(t *testing.T) {
	f := setupSharedDrivePermissionFixture(t)
	withPointerCommands(t, true)
	limit := limits.GetMaximumLimit(limits.SharingInviteType)
	limits.SetMaximumLimit(limits.SharingInviteType, 0)
	t.Cleanup(func() { limits.SetMaximumLimit(limits.SharingInviteType, limit) })

	invite := func(e *httpexpect.Expect, token, route, contactID string, attrs map[string]string) {
		t.Helper()
		e.POST(route).
			WithHeader("Authorization", "Bearer "+token).
			WithHeader("Content-Type", jsonAPIContentType).
			WithBytes(mustJSON(t, map[string]any{"data": map[string]any{
				"type": consts.Sharings, "attributes": attrs,
				"relationships": map[string]any{"recipients": map[string]any{
					"data": []map[string]string{{"id": contactID, "type": consts.Contacts}}}},
			}})).
			Expect().Status(400).Body().Contains(sharing.ErrInvitationNotSent.Error())
	}

	t.Run("owner", func(t *testing.T) {
		carol := createContact(t, f.env.acme, "Carol", "carol@example.net")
		dirID := f.env.outsideOfShareID
		invite(f.eOwner, f.ownerAppToken, "/sharings/drives", carol.ID(), map[string]string{"folder_id": dirID})
		requireFolderMoveJob(t, f.env.acme, dirID)
	})
	t.Run("member", func(t *testing.T) {
		e, token := f.newBettyClient(t)
		dan := createContact(t, f.env.betty, "Dan", "dan@example.net")
		dirID := createDirectory(t, f.eOwner, f.productID, "Nested drive", f.ownerAppToken)
		invite(e, token, "/sharings/drives/"+f.sharingID+"/"+dirID+"/drives", dan.ID(), map[string]string{})
		requireFolderMoveJob(t, f.env.acme, dirID)
	})
}

// A member destroys a pointer of the drive by PATCH: the app is told, as by
// the DELETE of the trash.
func TestAPointerDestroyedByPatchInADriveIsTold(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	env := setupSharedDrivesEnv(t)
	withDocsSender(t)
	eA, eB, _ := env.createClients(t)
	id := createFileWithMime(t, eA, env.productDirID, "Gone.docs-note", env.acmeToken, "application/vnd.twake.docs")
	makePointer(t, env.acme, id, "gone-doc")

	eB.PATCH("/sharings/drives/"+env.firstSharingID+"/"+id).
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		WithHeader("Content-Type", "application/json").
		WithBytes([]byte(`{"data": {"type": "io.cozy.files", "id": "` + id + `", "attributes": {"permanent_delete": true}}}`)).
		Expect().Status(200)

	jobs, err := job.GetAllJobs(env.acme)
	require.NoError(t, err)
	var told []string
	for _, j := range jobs {
		var event movedEvent
		if j.WorkerType == "pointer-events" && json.Unmarshal(j.Message, &event) == nil && event.Type == "com.twake.drive.file.destroyed.v1" {
			told = append(told, event.Data.ID)
		}
	}
	require.Equal(t, []string{id}, told)
}

// The owner moves a folder of their personal space into their shared drive,
// then out of it: a job tells each pointer under the folder, one event each,
// as if the pointer had left its folder for the same one in the other drive.
func TestAFolderMovedIntoADriveTellsItsPointers(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	env := setupSharedDrivesEnv(t)
	withPointerCommands(t, true)
	withDocsSender(t)
	eA, _, _ := env.createClients(t)
	const mime = "application/vnd.twake.docs"
	folderID := createRootDirectory(t, eA, "Folder plans", env.acmeToken)
	subID := createDirectory(t, eA, folderID, "Sub", env.acmeToken)
	id := createFileWithMime(t, eA, subID, "Deep.docs-note", env.acmeToken, mime)
	makePointer(t, env.acme, id, "deep-doc")
	person := desktopToken(t, env.acme)
	inDrive := map[string]string{"instance": "https://" + env.acme.Domain, "sharing_id": env.firstSharingID}

	told := func(n int) []movedEvent {
		var events []movedEvent
		require.Eventually(t, func() bool {
			events = movedEventsOf(t, env.acme, id)
			return len(events) >= n
		}, 10*time.Second, 50*time.Millisecond)
		return events
	}

	postDriveMove(t, eA, person, map[string]string{"dir_id": folderID}, with(inDrive, "dir_id", env.productDirID))
	events := told(1)
	require.Equal(t, subID, events[0].Data.DirID)
	require.Equal(t, subID, events[0].Data.From.DirID)
	require.Equal(t, "owner", events[0].Data.By)

	postDriveMove(t, eA, person, with(inDrive, "dir_id", folderID), map[string]string{"dir_id": consts.RootDirID})
	require.Len(t, told(2), 2, "the move out of the drive")

	// The folder made a drive: its pointers enter it.
	driveID := createDriveOnFolder(t, eA, env.acme, folderID, env.acmeToken,
		[]RecipientInfo{{Name: "Zed", Email: "zed@example.net"}})
	events = told(3)
	var into []string
	for _, event := range events {
		into = append(into, event.Data.DriveID)
	}
	require.Contains(t, into, driveID)

	// A folder of a drive made a nested drive: its pointers enter it.
	nestedDirID := createDirectory(t, eA, env.productDirID, "Nested plans", env.acmeToken)
	nestedID := createFileWithMime(t, eA, nestedDirID, "Nested.docs-note", env.acmeToken, mime)
	makePointer(t, env.acme, nestedID, "nested-doc")
	zed := createContact(t, env.acme, "Zed", "zed@example.net")
	nested := eA.POST("/sharings/drives/"+env.firstSharingID+"/"+nestedDirID+"/drives").
		WithHeader("Authorization", "Bearer "+env.acmeToken).
		WithHeader("Content-Type", jsonAPIContentType).
		WithBytes(mustJSON(t, map[string]interface{}{"data": map[string]interface{}{
			"type": consts.Sharings, "attributes": map[string]interface{}{"description": "Nested"},
			"relationships": map[string]interface{}{"recipients": map[string]interface{}{
				"data": []map[string]interface{}{{"id": zed.ID(), "type": consts.Contacts}}}},
		}})).
		Expect().Status(201).JSON(httpexpect.ContentOpts{MediaType: jsonAPIContentType}).
		Path("$.data.id").String().Raw()
	var nestedEvents []movedEvent
	require.Eventually(t, func() bool {
		nestedEvents = movedEventsOf(t, env.acme, nestedID)
		return len(nestedEvents) >= 1
	}, 10*time.Second, 50*time.Millisecond)
	require.Equal(t, nested, nestedEvents[0].Data.DriveID)
	require.Equal(t, env.firstSharingID, nestedEvents[0].Data.From.DriveID)
}

// A member makes a folder of the drive a nested drive, through the owner: the
// pointers under it enter it, told as the gesture of the member.
func TestAFolderMadeANestedDriveByAMemberTellsItsPointers(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	f := setupSharedDrivePermissionFixture(t)
	withPointerCommands(t, true)
	withDocsSender(t)
	eBetty, _ := f.newBettyClient(t)
	dirID := createDirectory(t, f.eOwner, f.productID, "Nested by Betty", f.ownerAppToken)
	id := createFileWithMime(t, f.eOwner, dirID, "Nested.docs-note", f.ownerAppToken, "application/vnd.twake.docs")
	makePointer(t, f.env.acme, id, "member-nested-doc")
	carol := createContact(t, f.env.betty, "Carol", "carol@example.net")

	nested := eBetty.POST("/sharings/drives/"+f.sharingID+"/"+dirID+"/drives").
		WithHeader("Authorization", "Bearer "+desktopToken(t, f.env.betty)).
		WithHeader("Content-Type", jsonAPIContentType).
		WithBytes(mustJSON(t, map[string]interface{}{"data": map[string]interface{}{
			"type": consts.Sharings, "attributes": map[string]interface{}{"description": "Nested"},
			"relationships": map[string]interface{}{"recipients": map[string]interface{}{
				"data": []map[string]interface{}{{"id": carol.ID(), "type": consts.Contacts}}}},
		}})).
		Expect().Status(201).JSON(httpexpect.ContentOpts{MediaType: jsonAPIContentType}).
		Path("$.data.id").String().Raw()

	var events []movedEvent
	require.Eventually(t, func() bool {
		events = movedEventsOf(t, f.env.acme, id)
		return len(events) >= 1
	}, 10*time.Second, 50*time.Millisecond)
	require.Equal(t, nested, events[0].Data.DriveID)
	require.Equal(t, f.sharingID, events[0].Data.From.DriveID)
	require.Equal(t, "member", events[0].Data.By)
}

// A member moves a folder of their personal space into the drive of another
// instance of the stack: each pointer under it keeps the identity of its
// document and is told with the drives decided at the move, as the folders
// it left are destroyed before the job runs.
func TestAFolderMovedFromAnotherInstanceTellsItsPointers(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	env := setupSharedDrivesEnv(t)
	withPointerCommands(t, true)
	_, eB, _ := env.createClients(t)
	const mime = "application/vnd.twake.docs"
	folderID := createRootDirectory(t, eB, "Across folder", env.bettyToken)
	subID := createDirectory(t, eB, folderID, "Sub", env.bettyToken)
	id := createFileWithMime(t, eB, subID, "Deep.docs-note", env.bettyToken, mime)
	makePointer(t, env.betty, id, "across-folder-doc")
	plain := createFile(t, eB, subID, "Notes.txt", env.bettyToken)
	waiting := createFileWithMime(t, eB, subID, "Waiting.docs-note", env.bettyToken, mime)
	doc, err := env.betty.VFS().FileByID(waiting)
	require.NoError(t, err)
	doc.Pointer = &vfs.Pointer{ExternalID: "copied-doc", CopyOf: "copied-doc"}
	require.NoError(t, couchdb.UpdateDoc(env.betty, doc))

	before := time.Now().Add(-time.Second)
	postDriveMove(t, eB, desktopToken(t, env.betty), map[string]string{"dir_id": folderID},
		map[string]string{"instance": "https://" + env.acme.Domain, "sharing_id": env.firstSharingID, "dir_id": env.productDirID})

	dir, err := env.acme.VFS().DirByID(env.productDirID)
	require.NoError(t, err)
	moved, err := env.acme.VFS().FileByPath(dir.Fullpath + "/Across folder/Sub/Deep.docs-note")
	require.NoError(t, err)
	require.NotNil(t, moved.Pointer)
	require.Equal(t, "across-folder-doc", moved.Pointer.ExternalID)
	_, err = env.acme.VFS().FileByPath(dir.Fullpath + "/Across folder/Sub/Notes.txt")
	require.NoError(t, err)
	_, err = env.betty.VFS().FileByID(id)
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = env.betty.VFS().FileByID(plain)
	require.ErrorIs(t, err, os.ErrNotExist)

	events := movedEventsOf(t, env.acme, moved.ID())
	require.Len(t, events, 1)
	require.Equal(t, moved.DirID, events[0].Data.DirID)
	require.Equal(t, env.firstSharingID, events[0].Data.DriveID)
	require.Equal(t, id, events[0].Data.From.ID)
	require.Equal(t, env.betty.Domain, events[0].Data.From.Instance)
	require.Equal(t, subID, events[0].Data.From.DirID)
	require.Empty(t, events[0].Data.From.DriveID)
	require.Equal(t, "member", events[0].Data.By)
	movedAt, err := time.Parse(time.RFC3339Nano, events[0].Data.UpdatedAt)
	require.NoError(t, err)
	require.True(t, movedAt.After(before), "dated at the move: the side service dates its answer with it")

	// A copy waiting for its document goes as a copy moved alone: into a
	// drive, it is told as a new copy.
	arrivedCopy, err := env.acme.VFS().FileByPath(dir.Fullpath + "/Across folder/Sub/Waiting.docs-note")
	require.NoError(t, err)
	require.Equal(t, "copied-doc", arrivedCopy.Pointer.CopyOf)
	require.Len(t, copiedEventsOf(t, env.acme, arrivedCopy.ID()), 1)
	require.Empty(t, movedEventsOf(t, env.acme, arrivedCopy.ID()))

	// A pointer that cannot leave stays where it was, alone with its
	// identity, and the move stops there.
	stuckDir := createRootDirectory(t, eB, "Stuck folder", env.bettyToken)
	first := createFileWithMime(t, eB, stuckDir, "A.docs-note", env.bettyToken, mime)
	makePointer(t, env.betty, first, "first-doc")
	second := createFileWithMime(t, eB, stuckDir, "B.docs-note", env.bettyToken, mime)
	makePointer(t, env.betty, second, "second-doc")
	prev := sharings.DestroySource
	sharings.DestroySource = func(fs vfs.VFS, file *vfs.FileDoc) error {
		if file.ID() == second {
			return files.WrapVfsError(vfs.ErrConflict)
		}
		return prev(fs, file)
	}
	t.Cleanup(func() { sharings.DestroySource = prev })
	eB.POST("/sharings/drives/move").
		WithHeader("Authorization", "Bearer "+desktopToken(t, env.betty)).
		WithJSON(map[string]interface{}{"source": map[string]string{"dir_id": stuckDir},
			"dest": map[string]string{"instance": "https://" + env.acme.Domain, "sharing_id": env.firstSharingID, "dir_id": env.productDirID}}).
		Expect().Status(409)
	stuck, err := env.betty.VFS().FileByID(second)
	require.NoError(t, err)
	require.Equal(t, "second-doc", stuck.Pointer.ExternalID)
	_, err = env.acme.VFS().FileByPath(dir.Fullpath + "/Stuck folder/B.docs-note")
	require.ErrorIs(t, err, os.ErrNotExist, "no copy of the pointer left in place")
	_, err = env.acme.VFS().FileByPath(dir.Fullpath + "/Stuck folder/A.docs-note")
	_, errSrc := env.betty.VFS().FileByID(first)
	require.True(t, (err == nil) != (errSrc == nil), "the first pointer is on one instance only")
}

// A folder of the personal space moved into a drive of another instance:
// before each pointer leaves, the stack keeps that it left the personal
// space, so that a refusal puts it back in the folder of its app.
func TestAPointerMovedWithAPersonalFolderAcrossKeepsThePersonalSpace(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	env := setupSharedDrivesEnv(t)
	withPointerCommands(t, true)
	_, eB, _ := env.createClients(t)
	const mime = "application/vnd.twake.docs"
	folderID := createRootDirectory(t, eB, "Two pointers", env.bettyToken)
	first := createFileWithMime(t, eB, folderID, "A.docs-note", env.bettyToken, mime)
	makePointer(t, env.betty, first, "first-doc")
	second := createFileWithMime(t, eB, folderID, "B.docs-note", env.bettyToken, mime)
	makePointer(t, env.betty, second, "second-doc")

	kept := map[string]any{}
	prev := sharings.DestroySource
	sharings.DestroySource = func(fs vfs.VFS, file *vfs.FileDoc) error {
		if file.Pointer != nil {
			var doc couchdb.JSONDoc
			id := "moved-out:" + mime + ":" + folderID + ":" + file.Pointer.ExternalID
			require.NoError(t, couchdb.GetDoc(env.betty, consts.PointerSyncs, id, &doc), "kept before it leaves")
			kept[file.Pointer.ExternalID] = doc.M["personal"]
		}
		return prev(fs, file)
	}
	t.Cleanup(func() { sharings.DestroySource = prev })
	postDriveMove(t, eB, desktopToken(t, env.betty), map[string]string{"dir_id": folderID},
		map[string]string{"instance": "https://" + env.acme.Domain, "sharing_id": env.firstSharingID, "dir_id": env.productDirID})
	require.Equal(t, map[string]any{"first-doc": true, "second-doc": true}, kept)
}

// An editor moves a folder out of the drive to her instance: before each
// pointer leaves, the drive it left is kept for it, under the folder its
// event names, so that a refusal read while the move runs, or after, puts it
// back at the root of that drive.
func TestAPointerMovedWithItsFolderOutOfADriveKeepsTheDrive(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	env := setupSharedDrivesEnv(t)
	withPointerCommands(t, true)
	eA, eB, _ := env.createClients(t)
	const mime = "application/vnd.twake.docs"
	folderID := createDirectory(t, eA, env.productDirID, "Out", env.acmeToken)
	first := createFileWithMime(t, eA, folderID, "A.docs-note", env.acmeToken, mime)
	makePointer(t, env.acme, first, "first-doc")
	second := createFileWithMime(t, eA, folderID, "B.docs-note", env.acmeToken, mime)
	makePointer(t, env.acme, second, "second-doc")
	mineID := createRootDirectory(t, eB, "Mine", env.bettyToken)

	kept := map[string]string{}
	prev := sharings.DestroySource
	sharings.DestroySource = func(fs vfs.VFS, file *vfs.FileDoc) error {
		if file.Pointer != nil {
			var doc couchdb.JSONDoc
			id := "moved-out:" + mime + ":" + folderID + ":" + file.Pointer.ExternalID
			require.NoError(t, couchdb.GetDoc(env.acme, consts.PointerSyncs, id, &doc), "kept before it leaves")
			kept[file.Pointer.ExternalID], _ = doc.M["drive"].(string)
		}
		return prev(fs, file)
	}
	t.Cleanup(func() { sharings.DestroySource = prev })
	postDriveMove(t, eB, desktopToken(t, env.betty),
		map[string]string{"instance": "https://" + env.acme.Domain, "sharing_id": env.firstSharingID, "dir_id": folderID},
		map[string]string{"dir_id": mineID})
	require.Equal(t, map[string]string{"first-doc": env.firstSharingID, "second-doc": env.firstSharingID}, kept)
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
