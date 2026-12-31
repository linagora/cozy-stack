package sharings_test

import (
	"fmt"
	"net/url"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/gavv/httpexpect/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// captureWriter makes the write requests of one person.
type captureWriter struct {
	t      *testing.T
	client *httpexpect.Expect
	token  string
	// files is the prefix of the routes of the files: /files, or a drive.
	files string
}

func (w captureWriter) send(method, path string, query url.Values, contentType, body string) *httpexpect.Response {
	w.t.Helper()
	req := w.client.Request(method, path).WithHeader("Authorization", "Bearer "+w.token)
	for key := range query {
		req = req.WithQuery(key, query.Get(key))
	}
	if body != "" {
		req = req.WithHeader("Content-Type", contentType).WithBytes([]byte(body))
	}
	return req.Expect()
}

// write makes a request that must succeed, and returns the id of its document.
func (w captureWriter) write(method, path string, query url.Values, contentType, body string) string {
	w.t.Helper()
	return w.send(method, path, query, contentType, body).
		StatusRange(httpexpect.Status2xx).
		JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object().Path("$.data.id").String().NotEmpty().Raw()
}

// refuse makes a write request that the stack must refuse before it writes.
func (w captureWriter) refuse(method, path string, query url.Values, header, value string) {
	w.t.Helper()
	req := w.client.Request(method, path).
		WithHeader("Authorization", "Bearer "+w.token).
		WithHeader(header, value).
		WithHeader("Content-Type", "text/plain").
		WithBytes([]byte("refused"))
	for key := range query {
		req = req.WithQuery(key, query.Get(key))
	}
	req.Expect().Status(412)
}

func (w captureWriter) create(dirID, name, typ, content string) string {
	w.t.Helper()
	query := url.Values{"Name": {name}, "Type": {typ}}
	return w.write("POST", w.files+"/"+dirID, query, "text/plain", content)
}

func (w captureWriter) overwrite(fileID, content string) {
	w.t.Helper()
	w.write("PUT", w.files+"/"+fileID, nil, "text/plain", content)
}

func (w captureWriter) patch(fileID, attributes string) {
	w.t.Helper()
	body := fmt.Sprintf(`{"data": {"type": "io.cozy.files", "id": %q, "attributes": %s}}`, fileID, attributes)
	w.write("PATCH", w.files+"/"+fileID, nil, "application/vnd.api+json", body)
}

func TestCaptureOfWrites(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, eB, _ := env.createClients(t)
	driveID, dirID := env.firstSharingID, env.productDirID
	driveRoute := "/sharings/drives/" + driveID
	events := testutils.CaptureEvents(env.acme)
	// The tokens of the setup stand for no person, see ServiceTokens.
	acmeService, bettyService := env.acmeToken, env.bettyToken
	env.acmeToken = desktopToken(t, env.acme)
	env.bettyToken = desktopToken(t, env.betty)

	// requireEvent checks that there is one event, and returns its item.
	requireEvent := func(t *testing.T, action capture.Action, actor capture.Actor, via capture.Via) capture.Item {
		t.Helper()
		got := events(t)
		require.Len(t, got, 1)
		assert.Equal(t, action, got[0].Action)
		assert.Equal(t, actor, got[0].Actor)
		assert.Equal(t, via, got[0].Via)
		assert.NotZero(t, got[0].Time)
		item := got[0].Item
		// The time of the write is checked where it is read: the pointer events.
		item.UpdatedAt = time.Time{}
		return item
	}

	// The URL the owner has for Betty is not the domain of her requests on this
	// stack: the actor takes its domain from the member, as its name.
	betty := capture.Actor{Name: "Betty", Email: "betty@example.net", Domain: strings.TrimPrefix(env.tsB.URL, "http://")}
	require.NotEqual(t, env.betty.Domain, betty.Domain)
	throughDrive := capture.Via{Type: capture.ViaSharing, ID: driveID}

	// The same writes by each person who can make them.
	testWrites := func(t *testing.T, w captureWriter, actor capture.Actor, via capture.Via) {
		fileID := w.create(dirID, "uploaded.txt", consts.FileType, "one")
		item := requireEvent(t, capture.Created, actor, via)
		assert.Equal(t, capture.Item{
			ID: fileID, Type: consts.FileType, Name: "uploaded.txt", DirID: dirID,
			Mime: "text/plain", Class: "text",
		}, item)

		w.overwrite(fileID, "two")
		assert.Equal(t, fileID, requireEvent(t, capture.Updated, actor, via).ID)

		w.overwrite(fileID, "two")
		assert.Empty(t, events(t), "same content")

		w.refuse("POST", w.files+"/"+dirID, url.Values{"Name": {"refused.txt"}, "Type": {consts.FileType}},
			"Content-MD5", "rL0Y20zC+Fzt72VPzMSk2A==")
		w.refuse("PUT", w.files+"/"+fileID, nil, "If-Match", "1-stale")
		assert.Empty(t, events(t), "writes refused by the stack")

		copyID := w.write("POST", w.files+"/"+fileID+"/copy", nil, "", "")
		assert.Equal(t, copyID, requireEvent(t, capture.Created, actor, via).ID)

		folderID := w.create(dirID, "folder", consts.DirType, "")
		item = requireEvent(t, capture.Created, actor, via)
		assert.Equal(t, capture.Item{ID: folderID, Type: consts.DirType, Name: "folder", DirID: dirID}, item)

		importedID := w.create(dirID, "imported.cozy-note", consts.FileType, "# Title")
		item = requireEvent(t, capture.Created, actor, via)
		assert.Equal(t, importedID, item.ID)
		assert.Equal(t, consts.NoteMimeType, item.Mime)

		w.overwrite(importedID, "# Other title")
		assert.Equal(t, importedID, requireEvent(t, capture.Updated, actor, via).ID)

		w.patch(fileID, `{"name": "renamed.txt"}`)
		w.patch(fileID, fmt.Sprintf(`{"dir_id": %q}`, folderID))
		w.patch(folderID, `{"name": "renamed"}`)
		assert.Empty(t, events(t), "renames and moves inside the drive")

		// The other people create the same names. A folder that holds a file
		// gives one event, for the folder.
		for id, typ := range map[string]string{folderID: consts.DirType, copyID: consts.FileType, importedID: consts.FileType} {
			w.write("DELETE", w.files+"/"+id, nil, "", "")
			item = requireEvent(t, capture.Trashed, actor, via)
			assert.Equal(t, id, item.ID)
			assert.Equal(t, typ, item.Type)
			assert.Equal(t, consts.TrashDirID, item.DirID)
		}
	}

	// testRestore restores a file of the trash: a visitor of a link cannot.
	testRestore := func(t *testing.T, w captureWriter, actor capture.Actor, via capture.Via) {
		fileID := w.create(dirID, path.Base(t.Name())+".txt", consts.FileType, "restored")
		w.write("DELETE", w.files+"/"+fileID, nil, "", "")
		require.Len(t, events(t), 2)
		w.write("POST", w.files+"/trash/"+fileID, nil, "", "")
		item := requireEvent(t, capture.Restored, actor, via)
		assert.Equal(t, fileID, item.ID)
		assert.Equal(t, dirID, item.DirID)
	}

	testNote := func(t *testing.T, w captureWriter, route string, actor capture.Actor, via capture.Via) {
		noteID := createNote(t, w.client, route, dirID, "New note", w.token)
		assert.Equal(t, noteID, requireEvent(t, capture.Created, actor, via).ID)
	}

	// wholeLink gives the code of a link on all the files of an instance.
	wholeLink := func(t *testing.T, inst *instance.Instance) (string, capture.Via) {
		perms := permission.Set{{Type: consts.Files, Verbs: permission.ALL}}
		code, err := inst.CreateShareCode("whole", "")
		require.NoError(t, err)
		link, err := permission.CreateShareSet(inst,
			&permission.Permission{Type: permission.TypeWebapp, Permissions: perms}, consts.Apps+"/whole",
			map[string]string{"whole": code}, nil, permission.Permission{Permissions: perms}, nil, false)
		require.NoError(t, err)
		return code, capture.Via{Type: capture.ViaLink, ID: link.ID()}
	}
	bettyLinkCode, _ := wholeLink(t, env.betty)
	daveCode, _ := driveProxyOtherMemberCodes(t, env)
	// Betty does not act, but her instance uses her drive code for them.
	notBetty := map[string]string{"visitor of a link of Betty": bettyLinkCode, "Dave with a code of Betty": daveCode}
	testNotBetty := func(t *testing.T) {
		for name, code := range notBetty {
			w := captureWriter{t, eB, code, driveRoute}
			fileID := w.create(dirID, name+".txt", consts.FileType, "not Betty")
			assert.Equal(t, fileID, requireEvent(t, capture.Created, capture.Actor{Anonymous: true}, throughDrive).ID, name)
			w.write("DELETE", driveRoute+"/"+fileID, nil, "", "")
			assert.Equal(t, fileID, requireEvent(t, capture.Trashed, capture.Actor{Anonymous: true}, throughDrive).ID, name)

			eB.POST(driveRoute+"/"+dirID).
				WithQuery("Name", path.Base(t.Name())+" "+name+" forged.txt").WithQuery("Type", consts.FileType).
				WithHeader("Authorization", "Bearer "+code).
				WithHeader(middlewares.DriveActorHeader, string(middlewares.ActorOwner)).
				WithBytes([]byte("forged")).
				Expect().Status(201)
			requireEvent(t, capture.Created, capture.Actor{Anonymous: true}, throughDrive)
		}
	}
	testService := func(t *testing.T) {
		w := captureWriter{t, eB, bettyService, driveRoute}
		w.create(dirID, path.Base(t.Name())+".txt", consts.FileType, "service")
		service := betty
		service.Service = true
		requireEvent(t, capture.Created, service, throughDrive)
	}
	// The files moved to the drive from the instance of Betty.
	testMovedNotByBetty := func(t *testing.T) {
		src := captureWriter{t, eB, env.bettyToken, "/files"}
		for name, code := range notBetty {
			fileID := src.create("", path.Base(t.Name())+" "+name+".txt", consts.FileType, "not Betty")
			postMove(t, eB, code, fmt.Sprintf(`{
				"source": {"file_id": %q},
				"dest": {"instance": "https://%s", "sharing_id": %q, "dir_id": %q}
			}`, fileID, env.acme.Domain, driveID, dirID))
			requireEvent(t, capture.Created, capture.Actor{Anonymous: true}, throughDrive)
		}
	}

	t.Run("MemberOfAnotherStack", func(t *testing.T) {
		w := captureWriter{t, eB, env.bettyToken, driveRoute}
		testWrites(t, w, betty, throughDrive)
		testRestore(t, w, betty, throughDrive)
		testNote(t, w, driveRoute+"/notes", betty, throughDrive)
	})
	t.Run("NotTheMemberOfAnotherStack", testNotBetty)
	t.Run("ServiceOfAMemberOfAnotherStack", testService)
	t.Run("CodeGivenToOpenAFile", func(t *testing.T) {
		s, err := sharing.FindSharing(env.betty, driveID)
		require.NoError(t, err)
		w := captureWriter{t, eA, s.Credentials[0].DriveToken, "/files"}
		w.create(dirID, "opened by Betty.txt", consts.FileType, "opened")
		requireEvent(t, capture.Created, betty, throughDrive)
	})

	// From now on, the owner's URL on the drive of Betty is the domain of an
	// instance of this stack: there is no proxy request.
	bettySharing, err := sharing.FindSharing(env.betty, driveID)
	require.NoError(t, err)
	bettySharing.Members[0].Instance = "http://" + env.acme.Domain
	require.NoError(t, couchdb.UpdateDoc(env.betty, bettySharing))

	t.Run("MemberOfTheSameStack", func(t *testing.T) {
		w := captureWriter{t, eB, env.bettyToken, driveRoute}
		testWrites(t, w, betty, throughDrive)
		testRestore(t, w, betty, throughDrive)
		testNote(t, w, driveRoute+"/notes", betty, throughDrive)
	})
	t.Run("NotTheMemberOfTheSameStack", testNotBetty)

	t.Run("ServiceTokens", func(t *testing.T) {
		owner := captureWriter{t, eA, acmeService, "/files"}
		owner.create(dirID, "owner-service.txt", consts.FileType, "service")
		requireEvent(t, capture.Created, capture.Actor{Domain: env.acme.Domain, Owner: true, Service: true}, capture.Via{})

		// Through the shortcut of the drive proxy, the token of the member's
		// instance still tells.
		testService(t)

		// And for a copy from the personal drive of the member.
		personalID := captureWriter{t, eB, bettyService, "/files"}.
			create("", "personal-service.txt", consts.FileType, "service")
		postMove(t, eB, bettyService, fmt.Sprintf(`{
			"source": {"file_id": %q},
			"dest": {"instance": "https://%s", "sharing_id": %q, "dir_id": %q},
			"copy": true
		}`, personalID, env.acme.Domain, driveID, dirID))
		service := betty
		service.Service = true
		requireEvent(t, capture.Created, service, throughDrive)
	})

	t.Run("FolderCreatedByItsPath", func(t *testing.T) {
		code, throughLink := wholeLink(t, env.acme)
		w := captureWriter{t, eA, code, "/files"}
		visitor := capture.Actor{Anonymous: true}
		createAt := func(path, recursive string) string {
			query := url.Values{"Path": {path}, "Type": {consts.DirType}, "Recursive": {recursive}}
			return w.write("POST", "/files/", query, "", "")
		}

		folderID := createAt("/by path", "")
		assert.Equal(t, folderID, requireEvent(t, capture.Created, visitor, throughLink).ID)

		leafID := createAt("/by path/new/leaf", "true")
		assert.Equal(t, leafID, requireEvent(t, capture.Created, visitor, throughLink).ID)

		assert.Equal(t, leafID, createAt("/by path/new/leaf", "true"))
		assert.Empty(t, events(t), "the folder already exists")
	})

	t.Run("VisitorOfALink", func(t *testing.T) {
		perms := permission.Set{{Type: consts.Files, Verbs: permission.ALL, Values: []string{env.firstRootDirID}}}
		code, err := env.acme.CreateShareCode("link", "")
		require.NoError(t, err)
		link, err := permission.CreateShareSet(env.acme,
			&permission.Permission{Type: permission.TypeWebapp, Permissions: perms}, consts.Apps+"/drive",
			map[string]string{"link": code}, nil, permission.Permission{Permissions: perms}, nil, false)
		require.NoError(t, err)
		w := captureWriter{t, eA, code, "/files"}
		visitor := capture.Actor{Anonymous: true}
		throughLink := capture.Via{Type: capture.ViaLink, ID: link.ID()}
		testWrites(t, w, visitor, throughLink)
		testNote(t, w, "/notes", visitor, throughLink)

		shortcutID := w.write("POST", "/shortcuts", nil, "application/vnd.api+json", fmt.Sprintf(`{"data": {
			"type": "io.cozy.files.shortcuts",
			"attributes": {"name": "link.url", "url": "https://example.net/", "dir_id": %q}
		}}`, dirID))
		assert.Equal(t, shortcutID, requireEvent(t, capture.Created, visitor, throughLink).ID)
	})

	t.Run("Owner", func(t *testing.T) {
		w := captureWriter{t, eA, env.acmeToken, "/files"}
		owner := capture.Actor{Domain: env.acme.Domain, Owner: true}
		testWrites(t, w, owner, capture.Via{})

		firstVersion := func(fileID string) string {
			return w.send("GET", "/files/"+fileID, nil, "", "").Status(200).
				JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
				Object().Path("$.data.relationships.old_versions.data[0].id").String().NotEmpty().Raw()
		}
		fileID := w.create(dirID, "reverted.txt", consts.FileType, "one")
		w.overwrite(fileID, "two")
		require.Len(t, events(t), 2)
		w.write("POST", "/files/revert/"+firstVersion(fileID), nil, "", "")
		assert.Equal(t, fileID, requireEvent(t, capture.Updated, owner, capture.Via{}).ID)

		sameID := w.create(dirID, "same.txt", consts.FileType, "one")
		w.overwrite(sameID, "two")
		w.overwrite(sameID, "one")
		require.Len(t, events(t), 3)
		w.write("POST", "/files/revert/"+firstVersion(sameID), nil, "", "")
		assert.Empty(t, events(t), "revert to a version with the same content")

		trashedID := w.create(dirID, "trashed", consts.DirType, "")
		w.create(trashedID, "inside.txt", consts.FileType, "inside")
		require.Len(t, events(t), 2)
		// One event for the folder, none for the file it holds.
		w.write("DELETE", "/files/"+trashedID, nil, "", "")
		item := requireEvent(t, capture.Trashed, owner, capture.Via{})
		assert.Equal(t, trashedID, item.ID)
		assert.Equal(t, consts.DirType, item.Type)
		w.write("POST", "/files/trash/"+trashedID, nil, "", "")
		item = requireEvent(t, capture.Restored, owner, capture.Via{})
		assert.Equal(t, trashedID, item.ID)
		assert.Equal(t, dirID, item.DirID)
	})

	t.Run("AutomaticWrite", func(t *testing.T) {
		w := captureWriter{t, eA, env.acmeToken, "/files"}
		query := url.Values{
			"Name": {"backup.jpg"}, "Type": {consts.FileType},
			"Metadata": {`{"backupDeviceIds": ["device"]}`},
		}
		w.write("POST", "/files/"+dirID, query, "image/jpeg", "photo")
		assert.Empty(t, events(t))
	})

	t.Run("BackupMetadataSentByAMember", func(t *testing.T) {
		w := captureWriter{t, eB, env.bettyToken, driveRoute}
		query := url.Values{
			"Name": {"hidden.jpg"}, "Type": {consts.FileType},
			"Metadata": {`{"backupDeviceIds": ["device"]}`},
		}
		w.write("POST", driveRoute+"/"+dirID, query, "image/jpeg", "photo")
		requireEvent(t, capture.Created, betty, throughDrive)
	})

	t.Run("MoveBetweenDrivesOfTheSameInstance", func(t *testing.T) {
		otherID, otherRootID, _ := createSharedDrive(t, DriveCreationMethodLegacy,
			env.acme, acmeService, env.tsA.URL, "Other drive", "Other drive", nil)
		acceptSharedDriveForBetty(t, env.acme, env.betty, env.tsA.URL, env.tsB.URL, otherID)
		w := captureWriter{t, eB, env.bettyToken, driveRoute}
		fileID := w.create(dirID, "moved.txt", consts.FileType, "moved")
		treeID := w.create(dirID, "moved", consts.DirType, "")
		w.create(treeID, "leaf.txt", consts.FileType, "leaf")
		events(t)

		moveTo := func(source, destDriveID, destDirID string) {
			instance := "https://" + env.acme.Domain
			postMove(t, eB, env.bettyToken, fmt.Sprintf(`{
				"source": {"instance": %q, "sharing_id": %q, %s},
				"dest": {"instance": %q, "sharing_id": %q, "dir_id": %q}
			}`, instance, driveID, source, instance, destDriveID, destDirID))
		}

		moveTo(fmt.Sprintf(`"file_id": %q`, fileID), driveID, env.meetingsDirID)
		moveTo(fmt.Sprintf(`"dir_id": %q`, treeID), driveID, env.meetingsDirID)
		assert.Empty(t, events(t), "moves inside the drive")

		throughOther := capture.Via{Type: capture.ViaSharing, ID: otherID}
		moveTo(fmt.Sprintf(`"file_id": %q`, fileID), otherID, otherRootID)
		item := requireEvent(t, capture.Created, betty, throughOther)
		assert.Equal(t, fileID, item.ID)
		assert.Equal(t, otherRootID, item.DirID)

		moveTo(fmt.Sprintf(`"dir_id": %q`, treeID), otherID, otherRootID)
		assert.Equal(t, treeID, requireEvent(t, capture.Created, betty, throughOther).ID)
	})

	t.Run("MoveAndCopyFromAnotherInstance", func(t *testing.T) {
		src := captureWriter{t, eB, env.bettyToken, "/files"}
		moveTo := func(source string, isCopy bool) *httpexpect.Object {
			return postMove(t, eB, env.bettyToken, fmt.Sprintf(`{
				"source": {%s},
				"dest": {"instance": "https://%s", "sharing_id": %q, "dir_id": %q},
				"copy": %t
			}`, source, env.acme.Domain, driveID, dirID, isCopy))
		}

		fileID := src.create("", "personal.txt", consts.FileType, "personal")
		copied := moveTo(fmt.Sprintf(`"file_id": %q`, fileID), true)
		item := requireEvent(t, capture.Created, betty, throughDrive)
		assert.Equal(t, copied.Path("$.data.id").String().Raw(), item.ID)
		assert.Equal(t, dirID, item.DirID)
		assert.Equal(t, "personal.txt", item.Name)

		treeID := src.create("", "tree", consts.DirType, "")
		src.create(treeID, "leaf.txt", consts.FileType, "leaf")
		moveTo(fmt.Sprintf(`"dir_id": %q`, treeID), false)
		var names []string
		for _, e := range events(t) {
			assert.Equal(t, capture.Created, e.Action)
			assert.Equal(t, betty, e.Actor)
			assert.Equal(t, throughDrive, e.Via)
			names = append(names, e.Item.Name)
		}
		assert.Equal(t, []string{"tree", "leaf.txt"}, names)

		testMovedNotByBetty(t)
	})

	t.Run("MoveToADriveOfAnotherStack", func(t *testing.T) {
		src := captureWriter{t, eB, env.bettyToken, "/files"}
		fileID := src.create("", "crossed.txt", consts.FileType, "crossed")
		treeID := src.create("", "crossed tree", consts.DirType, "")
		src.create(treeID, "leaf.txt", consts.FileType, "leaf")
		events(t)
		defer forceCrossStack(t, env.tsA.URL)()

		moveTo := func(source string) *httpexpect.Object {
			return postMove(t, eB, env.bettyToken, fmt.Sprintf(`{
				"source": {%s},
				"dest": {"instance": "https://%s", "sharing_id": %q, "dir_id": %q}
			}`, source, env.acme.Domain, driveID, dirID))
		}

		moved := moveTo(fmt.Sprintf(`"file_id": %q`, fileID))
		item := requireEvent(t, capture.Created, betty, throughDrive)
		assert.Equal(t, moved.Path("$.data.id").String().Raw(), item.ID)

		moveTo(fmt.Sprintf(`"dir_id": %q`, treeID))
		var names []string
		for _, e := range events(t) {
			assert.Equal(t, capture.Created, e.Action)
			assert.Equal(t, betty, e.Actor)
			assert.Equal(t, throughDrive, e.Via)
			names = append(names, e.Item.Name)
		}
		assert.Equal(t, []string{"crossed tree", "leaf.txt"}, names)

		testMovedNotByBetty(t)
	})

	t.Run("MoveToThePersonalDrive", func(t *testing.T) {
		w := captureWriter{t, eB, env.bettyToken, driveRoute}
		fileID := w.create(dirID, "taken back.txt", consts.FileType, "back")
		events(t)
		bettyEvents := testutils.CaptureEvents(env.betty)
		postMove(t, eB, env.bettyToken, fmt.Sprintf(`{
			"source": {"instance": "https://%s", "sharing_id": %q, "file_id": %q},
			"dest": {"dir_id": %q}
		}`, env.acme.Domain, driveID, fileID, consts.RootDirID))
		assert.Empty(t, events(t), "on the instance of the drive")
		assert.Empty(t, bettyEvents(t), "on the instance of the member")
	})

	t.Run("OwnerCopiesFromTheirPersonalDrive", func(t *testing.T) {
		w := captureWriter{t, eA, env.acmeToken, "/files"}
		fileID := w.create("", "from personal.txt", consts.FileType, "personal")
		events(t)
		copied := postMove(t, eA, env.acmeToken, fmt.Sprintf(`{
			"source": {"file_id": %q},
			"dest": {"instance": "https://%s", "sharing_id": %q, "dir_id": %q},
			"copy": true
		}`, fileID, env.acme.Domain, driveID, dirID))
		owner := capture.Actor{Domain: env.acme.Domain, Owner: true}
		item := requireEvent(t, capture.Created, owner, capture.Via{})
		assert.Equal(t, copied.Path("$.data.id").String().Raw(), item.ID)
		assert.Equal(t, dirID, item.DirID)
	})
}
