package sharings_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/driveevents"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/cozy/cozy-stack/web/files"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/gavv/httpexpect/v2"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Only the kind of token says who makes a request: nothing is assumed to be
// the owner's.
func TestTheGestureOfARequestIsTheOneOfItsToken(t *testing.T) {
	for typ, by := range map[string]string{
		permission.TypeWebapp: vfs.ByOwner, permission.TypeOauth: vfs.ByOwner, permission.TypeCLI: vfs.ByOwner,
		permission.TypeShareByLink: vfs.ByLink, permission.TypeSharePreview: vfs.ByLink,
		permission.TypeShareInteract: vfs.ByOther, permission.TypeKonnector: vfs.ByOther, permission.TypeRegister: vfs.ByOther, "new": vfs.ByOther,
	} {
		c := echo.New().NewContext(nil, nil)
		middlewares.ForcePermission(c, &permission.Permission{Type: typ})
		assert.Equal(t, vfs.Gesture{By: by}, files.GestureOf(c), typ)
		middlewares.SetAuthor(c, &middlewares.Author{Instance: "https://bob.example", Email: "bob@example.net"})
		assert.Equal(t, vfs.ByMember, files.GestureOf(c).By, typ)
	}
	// Without a token, nobody is named
	c := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/", nil), httptest.NewRecorder())
	middlewares.SetInstance(c, &instance.Instance{Domain: "alice.example"})
	assert.Equal(t, vfs.Gesture{}, files.GestureOf(c))
}

type change struct {
	domain             string
	created, destroyed bool
	by                 string
	author             bool
}

func recordChanges(t *testing.T) *[]change {
	t.Helper()
	var got []change
	var mu sync.Mutex
	prev := vfs.FileChanged
	vfs.FileChanged = func(db prefixer.Prefixer, olddoc, newdoc *vfs.FileDoc) {
		doc := newdoc
		if doc == nil {
			doc = olddoc
		}
		g := doc.Gesture()
		mu.Lock()
		got = append(got, change{db.DomainName(), olddoc == nil, newdoc == nil, g.By, g.Author != nil})
		mu.Unlock()
		prev(db, olddoc, newdoc)
	}
	t.Cleanup(func() { vfs.FileChanged = prev })
	return &got
}

// A konnector or a link of a member is not the member, on the instance of the
// owner, nor the owner where the file arrives.
func TestAKonnectorOrALinkOfAMemberIsNobody(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	env := setupSharedDrivesEnv(t)
	eA, eB, _ := env.createClients(t)
	bettySharing, err := sharing.FindSharing(env.betty, env.firstSharingID)
	require.NoError(t, err)
	bettySharing.Members[0].Instance = "http://" + env.acme.Domain
	require.NoError(t, couchdb.UpdateDoc(env.betty, bettySharing))

	all := permission.Set{permission.Rule{Type: consts.Files, Verbs: permission.ALL}}
	_, err = permission.CreateKonnectorSet(env.betty, "gesture", all, "1.0.0")
	require.NoError(t, err)
	konnector, err := env.betty.MakeJWT(consts.KonnectorAudience, "gesture", "", "", time.Now())
	require.NoError(t, err)
	link, err := env.betty.CreateShareCode("gesture", "")
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateDoc(env.betty, &permission.Permission{
		Type: permission.TypeShareByLink, Permissions: all, Codes: map[string]string{"gesture": link},
	}))

	got := recordChanges(t)
	only := func(label, domain, by string) {
		t.Helper()
		require.NotEmpty(t, *got, label)
		for _, c := range *got {
			assert.Equal(t, by, c.by, "%s: %+v", label, c)
			assert.False(t, c.author, "%s: %+v", label, c)
		}
		assert.Equal(t, domain, (*got)[0].domain, label)
		*got = nil
	}
	for token, by := range map[string]string{konnector: vfs.ByOther, link: vfs.ByLink} {
		file := createFile(t, eA, env.productDirID, by+".txt", env.acmeToken)
		*got = nil
		eB.PATCH("/sharings/drives/"+env.firstSharingID+"/"+file).
			WithHeader("Content-Type", "application/vnd.api+json").WithHeader("Authorization", "Bearer "+token).
			WithBytes([]byte(fmt.Sprintf(`{"data":{"type":"io.cozy.files","id":%q,"attributes":{"name":%q}}}`, file, by+"-renamed.txt"))).
			Expect().Status(200)
		only(by+" renames in the drive", env.acme.Domain, vfs.ByOther)

		src := `{"source": {"instance": "https://` + env.acme.Domain + `", "sharing_id": "` + env.firstSharingID + `", "file_id": "` + file + `"}, "dest": {"dir_id": "` + consts.RootDirID + `"}`
		postMove(t, eB, token, src+`, "copy": true}`)
		only(by+" copies to hers", env.betty.Domain, by)
		postMove(t, eB, token, src+`}`)
		only(by+" moves out of the drive", env.betty.Domain, by)

		mine := createFile(t, eB, "", by+"-mine.txt", env.bettyToken)
		*got = nil
		postMove(t, eB, token, `{"source": {"file_id": "`+mine+`"}, "dest": {"instance": "https://`+env.acme.Domain+`", "sharing_id": "`+env.firstSharingID+`", "dir_id": "`+env.productDirID+`"}, "copy": true}`)
		only(by+" copies into the drive", env.acme.Domain, by)
	}
}

// A member who takes a file or a folder out of the drive is named where it
// leaves, and is the owner where it arrives.
func TestAMemberIsNamedWhereTheFileLeaves(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	env := setupSharedDrivesEnv(t)
	eA, eB, _ := env.createClients(t)
	got := recordChanges(t)
	src := `{"source": {"instance": "https://` + env.acme.Domain + `", "sharing_id": "` + env.firstSharingID + `", `
	dest := `}, "dest": {"dir_id": "` + consts.RootDirID + `"}}`
	left := func(label string) {
		t.Helper()
		var away, arrived bool
		for _, c := range *got {
			if c.domain == env.acme.Domain && c.destroyed {
				away = true
				assert.Equal(t, vfs.ByMember, c.by, label)
				assert.True(t, c.author, label)
			}
			if c.domain == env.betty.Domain && c.created {
				arrived = true
				assert.Equal(t, vfs.ByOwner, c.by, label)
			}
		}
		assert.True(t, away, label)
		assert.True(t, arrived, label)
	}

	file := createFile(t, eA, env.productDirID, "out.txt", env.acmeToken)
	*got = nil
	postMove(t, eB, env.bettyToken, src+`"file_id": "`+file+`"`+dest)
	left("file")

	dir := createDirectory(t, eA, env.productDirID, "Out", env.acmeToken)
	doc, err := vfs.NewFileDoc("Plan.docs-note", dir, 0, nil, "application/vnd.twake.docs", "", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	doc.Metadata = vfs.Metadata{"externalId": "out"}
	f, err := env.acme.VFS().CreateFile(doc, nil)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	*got = nil
	postMove(t, eB, env.bettyToken, src+`"dir_id": "`+dir+`"`+dest)
	left("folder")

	gone := createFile(t, eA, env.productDirID, "gone.txt", env.acmeToken)
	*got = nil
	eA.PATCH("/files/"+gone).WithHeader("Content-Type", "application/vnd.api+json").WithHeader("Authorization", "Bearer "+env.acmeToken).
		WithBytes([]byte(`{"data":{"type":"io.cozy.files","id":"` + gone + `","attributes":{"permanent_delete":true}}}`)).Expect().Status(200)
	require.NotEmpty(t, *got)
	last := (*got)[len(*got)-1]
	assert.True(t, last.destroyed)
	assert.Equal(t, vfs.ByOwner, last.by)
}

func TestTheGesturesOnAFileAndAFolderNameWhoMakesThem(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	env := setupSharedDrivesEnv(t)
	eA, eB, _ := env.createClients(t)
	bettySharing, err := sharing.FindSharing(env.betty, env.firstSharingID)
	require.NoError(t, err)
	bettySharing.Members[0].Instance = "http://" + env.acme.Domain
	require.NoError(t, couchdb.UpdateDoc(env.betty, bettySharing))

	var mu sync.Mutex
	var last *vfs.Gesture
	prev, prevDir := vfs.FileChanged, vfs.DirChanged
	note := func(g vfs.Gesture) { mu.Lock(); last = &g; mu.Unlock() }
	vfs.FileChanged = func(db prefixer.Prefixer, olddoc, newdoc *vfs.FileDoc) {
		if newdoc != nil {
			note(newdoc.Gesture())
		}
		prev(db, olddoc, newdoc)
	}
	vfs.DirChanged = func(db prefixer.Prefixer, olddoc, newdoc *vfs.DirDoc) {
		note(newdoc.Gesture())
		prevDir(db, olddoc, newdoc)
	}
	t.Cleanup(func() { vfs.FileChanged, vfs.DirChanged = prev, prevDir })
	told := func(label, by string) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		require.NotNil(t, last, label)
		assert.Equal(t, by, last.By, label)
		assert.Equal(t, by == vfs.ByMember, last.Author != nil, label)
		last = nil
	}
	api := httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}
	patch := func(e *httpexpect.Expect, path, token, id, attrs string) {
		t.Helper()
		e.PATCH(path+id).WithHeader("Content-Type", "application/vnd.api+json").WithHeader("Authorization", "Bearer "+token).
			WithBytes([]byte(fmt.Sprintf(`{"data":{"type":"io.cozy.files","id":%q,"attributes":%s}}`, id, attrs))).Expect().Status(200)
	}
	drive := "/sharings/drives/" + env.firstSharingID + "/"

	file := createFile(t, eA, env.productDirID, "gesture.txt", env.acmeToken)
	told("created by the owner", vfs.ByOwner)
	patch(eA, "/files/", env.acmeToken, file, `{"name":"owner.txt"}`)
	told("renamed by the owner", vfs.ByOwner)
	patch(eB, drive, env.bettyToken, file, `{"name":"member.txt"}`)
	told("renamed by the member", vfs.ByMember)

	// A link in write on the folder
	perm := &permission.Permission{Permissions: permission.Set{permission.Rule{Type: consts.Files, Verbs: permission.ALL, Values: []string{env.productDirID}}}, Type: permission.TypeShareByLink}
	code, err := env.acme.CreateShareCode("gesture-link", "")
	require.NoError(t, err)
	perm.Codes = map[string]string{"link": code}
	require.NoError(t, couchdb.CreateDoc(env.acme, perm))
	patch(eA, "/files/", code, file, `{"name":"link.txt"}`)
	told("renamed by the link", vfs.ByLink)
	eA.POST("/files/"+file+"/copy").WithHeader("Authorization", "Bearer "+code).Expect().Status(201)
	told("copied by the link", vfs.ByLink)
	eA.DELETE("/files/"+file).WithHeader("Authorization", "Bearer "+code).Expect().Status(200)
	told("trashed by the link", vfs.ByLink)
	eA.POST("/files/trash/"+file).WithHeader("Authorization", "Bearer "+env.acmeToken).Expect().Status(200)
	told("restored by the owner", vfs.ByOwner)

	// A folder: moved, trashed, restored
	dir := createDirectory(t, eA, env.productDirID, "Folder", env.acmeToken)
	other := createDirectory(t, eA, env.productDirID, "Other", env.acmeToken)
	createFile(t, eA, dir, "inside.txt", env.acmeToken)
	told("in the folder", vfs.ByOwner)
	patch(eB, drive, env.bettyToken, dir, `{"dir_id":"`+other+`"}`)
	told("folder moved by the member", vfs.ByMember)
	patch(eA, "/files/", code, dir, `{"dir_id":"`+env.productDirID+`"}`)
	told("folder moved by the link", vfs.ByLink)
	eB.DELETE(drive+dir).WithHeader("Authorization", "Bearer "+env.bettyToken).Expect().Status(200)
	told("folder trashed by the member", vfs.ByMember)
	eA.POST("/files/trash/"+dir).WithHeader("Authorization", "Bearer "+env.acmeToken).Expect().Status(200).JSON(api)
	told("folder restored by the owner", vfs.ByOwner)

	// The route of the moves, on the instance of the owner, by the member
	source := `"source": {"instance": "https://` + env.acme.Domain + `", "sharing_id": "` + env.firstSharingID + `", `
	dest := `"dest": {"instance": "https://` + env.acme.Domain + `", "sharing_id": "` + env.firstSharingID + `", "dir_id": "` + other + `"}`
	postMove(t, eB, env.bettyToken, `{`+source+`"dir_id": "`+dir+`"}, `+dest+`}`)
	told("folder moved by the route of the moves", vfs.ByMember)

	// A copy to the drive of someone else is the member's there
	theirs := createFile(t, eA, env.productDirID, "theirs.txt", env.acmeToken)
	told("theirs", vfs.ByOwner)
	postMove(t, eB, env.bettyToken, `{`+source+`"file_id": "`+theirs+`"}, "dest": {"dir_id": "`+consts.RootDirID+`"}, "copy": true}`)
	told("copied by betty to hers: the owner there", vfs.ByOwner)
	mine := createFile(t, eB, "", "mine.txt", env.bettyToken)
	told("created by betty at hers", vfs.ByOwner)
	postMove(t, eB, env.bettyToken, `{"source": {"file_id": "`+mine+`"}, `+dest+`, "copy": true}`)
	told("copied into the drive by betty", vfs.ByMember)
}

// A folder that holds a pointer, made a drive by each route: the move of the
// pointer names who made the drive.
func TestTheRoutesThatMakeADriveNameWhoMakesIt(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	env := setupSharedDrivesEnv(t)
	eA, eB, _ := env.createClients(t)
	config.GetConfig().RabbitMQ.Enabled = true
	t.Cleanup(func() { config.GetConfig().RabbitMQ.Enabled = false })

	folder := func(name string) string {
		dir := createDirectory(t, eA, env.productDirID, name, env.acmeToken)
		doc, err := vfs.NewFileDoc(name+".docs-note", dir, 0, nil, "application/vnd.twake.docs", "", time.Now(), false, false, false, nil)
		require.NoError(t, err)
		doc.Metadata = vfs.Metadata{"externalId": name}
		f, err := env.acme.VFS().CreateFile(doc, nil)
		require.NoError(t, err)
		require.NoError(t, f.Close())
		return dir
	}
	moved := func(name string) *driveevents.File {
		t.Helper()
		jobs, err := job.GetAllJobs(env.acme)
		require.NoError(t, err)
		for _, j := range jobs {
			var event struct {
				Type string            `json:"type"`
				Data *driveevents.File `json:"data"`
			}
			if j.WorkerType == driveevents.WorkerType && json.Unmarshal(j.Message, &event) == nil &&
				event.Type == driveevents.FileMoved && event.Data.Metadata["externalId"] == name {
				return event.Data
			}
		}
		require.Fail(t, "no move told", name)
		return nil
	}

	createDriveOnFolder(t, eA, env.acme, folder("by-owner"), env.acmeToken, nil)
	assert.Equal(t, vfs.ByOwner, moved("by-owner").By)
	assert.Nil(t, moved("by-owner").Author)

	contact := createContact(t, env.betty, "Dave", "dave@example.net")
	eB.POST("/sharings/drives/"+env.firstSharingID+"/"+folder("by-member")+"/drives").
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		WithHeader("Content-Type", jsonAPIContentType).
		WithBytes(mustJSON(t, map[string]interface{}{"data": map[string]interface{}{
			"type": consts.Sharings, "attributes": map[string]interface{}{"description": "nested"},
			"relationships": map[string]interface{}{"recipients": map[string]interface{}{"data": []map[string]interface{}{{"id": contact.ID(), "type": consts.Contacts}}}},
		}})).Expect().Status(201)
	assert.Equal(t, vfs.ByMember, moved("by-member").By)
	require.NotNil(t, moved("by-member").Author)
	assert.Equal(t, "betty@example.net", moved("by-member").Author.Email)

	eA.POST("/sharings/").
		WithHeader("Authorization", "Bearer "+env.acmeToken).
		WithHeader("Content-Type", jsonAPIContentType).
		WithBytes(mustJSON(t, map[string]interface{}{"data": map[string]interface{}{
			"type": consts.Sharings,
			"attributes": map[string]interface{}{"description": "by rules", "drive": true, "rules": []map[string]interface{}{{
				"title": "by rules", "doctype": consts.Files, "values": []string{folder("by-rules")}, "add": "sync", "update": "sync", "remove": "sync",
			}}},
		}})).Expect().Status(201)
	assert.Equal(t, vfs.ByOwner, moved("by-rules").By)
}
