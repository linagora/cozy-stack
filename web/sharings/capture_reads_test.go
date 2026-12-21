package sharings_test

import (
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/utils"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/gavv/httpexpect/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// captureReader makes the read requests of one person.
type captureReader struct {
	t      *testing.T
	client *httpexpect.Expect
	token  string
	// files is the prefix of the routes of the files: /files, or a drive.
	files string
	// headers are added to each request.
	headers map[string]string
}

func (r captureReader) request(method, path string, query url.Values) *httpexpect.Request {
	r.t.Helper()
	req := r.client.Request(method, path).WithHeaders(r.headers)
	if r.token != "" {
		req = req.WithHeader("Authorization", "Bearer "+r.token)
	}
	for key := range query {
		req = req.WithQuery(key, query.Get(key))
	}
	return req
}

func (r captureReader) get(path string, query url.Values) *httpexpect.Response {
	r.t.Helper()
	return r.request("GET", path, query).Expect().StatusRange(httpexpect.Status2xx)
}

// prepare asks for a temporary link, and returns its path.
func (r captureReader) prepare(route string, query url.Values, body string) string {
	r.t.Helper()
	req := r.request("POST", r.files+route, query)
	if body != "" {
		req = req.WithHeader("Content-Type", jsonAPIContentType).WithBytes([]byte(body))
	}
	return req.Expect().Status(200).
		JSON(httpexpect.ContentOpts{MediaType: jsonAPIContentType}).
		Object().Path("$.links.related").String().NotEmpty().Raw()
}

// thumbnails lists files, and returns the links of the thumbnails of one of them.
func (r captureReader) thumbnails(path, fileID string) map[string]interface{} {
	r.t.Helper()
	// The references give their files only when asked to.
	return thumbnailsIn(r.t, r.get(path, url.Values{"include": {"files"}}), fileID)
}

// search is thumbnails for the listings asked for with a body.
func (r captureReader) search(path, body, fileID string) map[string]interface{} {
	r.t.Helper()
	res := r.request("POST", path, nil).
		WithHeader("Content-Type", "application/json").WithBytes([]byte(body)).
		Expect().Status(200)
	return thumbnailsIn(r.t, res, fileID)
}

func thumbnailsIn(t *testing.T, res *httpexpect.Response, fileID string) map[string]interface{} {
	t.Helper()
	body := res.JSON(httpexpect.ContentOpts{MediaType: jsonAPIContentType}).Object().Raw()
	docs, _ := body["included"].([]interface{})
	if list, ok := body["data"].([]interface{}); ok {
		docs = append(docs, list...)
	} else {
		docs = append(docs, body["data"])
	}
	for _, doc := range docs {
		doc := doc.(map[string]interface{})
		if links, ok := doc["links"].(map[string]interface{}); ok && doc["id"] == fileID {
			return links
		}
	}
	require.Fail(t, "the file is not listed")
	return nil
}

// createImage stores an image without its content, which the thumbnail worker
// cannot read: only the thumbnails given here exist.
func createImage(t *testing.T, inst *instance.Instance, name, dirID string, formats []string, refs ...couchdb.DocReference) string {
	t.Helper()
	doc, err := vfs.NewFileDoc(name, dirID, 3, nil, "image/jpeg", "image", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	doc.ReferencedBy = refs
	require.NoError(t, inst.VFS().CreateFileDoc(doc))
	for _, format := range formats {
		thumb, err := inst.ThumbsFS().CreateThumb(doc, format)
		require.NoError(t, err)
		_, err = thumb.Write([]byte("foo"))
		require.NoError(t, err)
		require.NoError(t, thumb.Commit())
	}
	return doc.ID()
}

func TestCaptureOfReads(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, eB, _ := env.createClients(t)
	driveID, rootID, dirID := env.firstSharingID, env.firstRootDirID, env.productDirID
	driveRoute := "/sharings/drives/" + driveID
	acmeToken, bettyToken := flagshipToken(t, env.acme), flagshipToken(t, env.betty)
	fileID := createFile(t, eA, dirID, "read.txt", acmeToken)
	subDirID := createDirectory(t, eA, dirID, "read", acmeToken)
	noteID := createNoteInDrive(t, eA, driveID, dirID, "Read", acmeToken)
	const albums = "io.cozy.photos.albums"
	imageID := createImage(t, env.acme, "read.jpg", dirID, vfs.ThumbnailFormatNames,
		couchdb.DocReference{Type: albums, ID: "album"})
	download := url.Values{"Dl": {"1"}}

	betty := capture.Actor{Name: "Betty", Email: "betty@example.net", Domain: strings.TrimPrefix(env.tsB.URL, "http://")}
	owner := capture.Actor{Domain: env.acme.Domain, Owner: true}
	visitor := capture.Actor{Anonymous: true}
	throughDrive := capture.Via{Type: capture.ViaSharing, ID: driveID}

	events := testutils.CaptureEvents(env.acme)
	requireEvent := func(t *testing.T, action capture.Action, itemID string, actor capture.Actor, via capture.Via) {
		t.Helper()
		got := events(t)
		require.Len(t, got, 1)
		assert.Equal(t, action, got[0].Action)
		assert.Equal(t, itemID, got[0].Item.ID)
		assert.NotEmpty(t, got[0].Item.Name)
		assert.Equal(t, actor, got[0].Actor)
		assert.Equal(t, via, got[0].Via)
	}
	linkWith := func(t *testing.T, name string, perms permission.Set) (string, capture.Via) {
		t.Helper()
		code, err := env.acme.CreateShareCode(name, "")
		require.NoError(t, err)
		pdoc, err := permission.CreateShareSet(env.acme,
			&permission.Permission{Type: permission.TypeWebapp, Permissions: perms}, consts.Apps+"/drive",
			map[string]string{name: code}, nil, permission.Permission{Permissions: perms}, nil, false)
		require.NoError(t, err)
		return code, capture.Via{Type: capture.ViaLink, ID: pdoc.ID()}
	}
	link := func(t *testing.T, name, itemID string) (string, capture.Via) {
		t.Helper()
		return linkWith(t, name, permission.Set{{Type: consts.Files, Verbs: permission.Verbs(permission.GET), Values: []string{itemID}}})
	}
	archiveOf := func(attributes string) string {
		return fmt.Sprintf(`{"data": {"type": %q, "attributes": {%s}}}`, consts.Archives, attributes)
	}

	// The same reads by each person who can make them.
	testReads := func(t *testing.T, r captureReader, actor capture.Actor, via capture.Via) {
		content := r.files + "/download/" + fileID

		r.get(content, nil).Body().IsEqual("foo")
		requireEvent(t, capture.Opened, fileID, actor, via)
		r.get(content, download)
		requireEvent(t, capture.Downloaded, fileID, actor, via)
		r.request("GET", content, nil).WithHeader("Range", "bytes=0-").Expect().Status(http.StatusPartialContent)
		requireEvent(t, capture.Opened, fileID, actor, via)
		// A person cannot pass for the document server.
		r.get(content, url.Values{"DocumentServer": {"1"}})
		requireEvent(t, capture.Opened, fileID, actor, via)

		r.request("GET", content, nil).WithHeader("Range", "bytes=1-").Expect().Status(http.StatusPartialContent)
		assert.Empty(t, events(t), "the rest of a content read by ranges")
		r.request("HEAD", content, nil).Expect().Status(200)
		assert.Empty(t, events(t), "HEAD")
		r.get(r.files+"/"+fileID, nil)
		assert.Empty(t, events(t), "metadata")

		body := archiveOf(fmt.Sprintf(`"ids": [%q, %q], "files": []`, fileID, subDirID))
		archive := r.prepare("/archive", nil, body)
		got := events(t)
		require.Len(t, got, 2)
		for i, id := range []string{fileID, subDirID} {
			assert.Equal(t, capture.Downloaded, got[i].Action)
			assert.Equal(t, id, got[i].Item.ID)
			assert.Equal(t, actor, got[i].Actor)
			assert.Equal(t, via, got[i].Via)
		}
		r.get(archive, nil)
		assert.Empty(t, events(t), "an archive is counted when it is asked for")
		r.request("POST", r.files+"/archive", nil).
			WithHeader("Content-Type", jsonAPIContentType).WithHeader("Accept", "application/zip").
			WithBytes([]byte(archiveOf(fmt.Sprintf(`"ids": [%q]`, fileID)))).
			Expect().Status(200)
		requireEvent(t, capture.Downloaded, fileID, actor, via)
	}

	// A temporary link is used without a token, by anybody who has it.
	testTemporaryLink := func(t *testing.T, r captureReader, actor capture.Actor, via capture.Via) {
		path := r.prepare("/downloads", url.Values{"Id": {fileID}}, "")
		assert.Empty(t, events(t), "a link asked for is not used yet")
		anybody := captureReader{t: t, client: r.client}
		anybody.get(path, nil).Body().IsEqual("foo")
		requireEvent(t, capture.Opened, fileID, actor, via)
		anybody.get(path, download)
		requireEvent(t, capture.Downloaded, fileID, actor, via)
		(captureReader{t: t, client: eA, token: acmeToken}).get(path, nil)
		requireEvent(t, capture.Opened, fileID, actor, via)
	}

	// A thumbnail is asked for without a token, as an image of a page.
	testThumbnails := func(t *testing.T, client *httpexpect.Expect, links map[string]interface{}, actor capture.Actor, via capture.Via) {
		t.Helper()
		events(t)
		anybody := captureReader{t: t, client: client}
		for _, format := range []string{"tiny", "small"} {
			anybody.get(links[format].(string), nil)
			assert.Empty(t, events(t), "the %s thumbnail of a list", format)
		}
		for _, format := range []string{"medium", "large"} {
			anybody.get(links[format].(string), nil)
			requireEvent(t, capture.Opened, imageID, actor, via)
		}
	}

	testDriveReads := func(t *testing.T, r captureReader, actor capture.Actor) {
		for _, id := range []string{rootID, subDirID} {
			r.get(driveRoute+"/"+id, nil)
			requireEvent(t, capture.Opened, rootID, actor, throughDrive)
		}
		r.get(driveRoute+"/"+dirID+"/size", nil)
		assert.Empty(t, events(t), "the size of a folder")

		code := openSharecode(t, r.client, driveRoute+"/notes/"+noteID+"/open", r.token)
		assert.Empty(t, events(t), "the parameters of a note")
		(captureReader{t: t, client: eA, token: code}).get("/notes/"+noteID, nil)
		requireEvent(t, capture.Opened, noteID, actor, throughDrive)
	}

	testMember := func(t *testing.T) {
		member := captureReader{t: t, client: eB, token: bettyToken, files: driveRoute}
		testReads(t, member, betty, throughDrive)
		testTemporaryLink(t, member, betty, throughDrive)
		testDriveReads(t, member, betty)
		testThumbnails(t, eB, member.thumbnails(driveRoute+"/"+dirID, imageID), betty, throughDrive)
		testThumbnails(t, eB, member.thumbnails(driveRoute+"/"+imageID, imageID), betty, throughDrive)

		// Its thumbnails are not made yet, so only the secret is checked.
		uploaded := member.request("POST", driveRoute+"/"+dirID, url.Values{"Type": {"file"}, "Name": {utils.RandomString(8) + ".jpg"}}).
			WithHeader("Content-Type", "image/jpeg").WithBytes([]byte("foo")).
			Expect().Status(201).JSON(httpexpect.ContentOpts{MediaType: jsonAPIContentType}).
			Object().Path("$.data.links.large").String().Raw()
		_, err := vfs.GetStore().GetFileReader(env.acme, path.Base(path.Dir(uploaded)))
		require.NoError(t, err)
		events(t)

		notMade := createImage(t, env.acme, utils.RandomString(8)+".jpg", dirID, nil)
		links := member.thumbnails(driveRoute+"/"+notMade, notMade)
		member.request("GET", links["large"].(string), nil).Expect().Status(404)
		assert.Empty(t, events(t), "a thumbnail not made yet")

		// The proxy does not forward the header that a client sends.
		member.headers = map[string]string{middlewares.ClientKindHeader: middlewares.ClientKindDesktop}
		member.get(driveRoute+"/download/"+fileID, nil)
		requireEvent(t, capture.Opened, fileID, betty, throughDrive)

		desktop := captureReader{t: t, client: eB, token: desktopToken(t, env.betty), files: driveRoute}
		desktop.get(driveRoute+"/download/"+fileID, download)
		desktop.get(driveRoute+"/"+subDirID, nil)
		desktop.prepare("/archive", nil, archiveOf(fmt.Sprintf(`"ids": [%q]`, fileID)))
		path := desktop.prepare("/downloads", url.Values{"Id": {fileID}}, "")
		anybody := captureReader{t: t, client: eB}
		anybody.get(path, download)
		anybody.get(desktop.thumbnails(driveRoute+"/"+dirID, imageID)["large"].(string), nil)
		assert.Empty(t, events(t), "the desktop client")
	}
	t.Run("MemberOfAnotherStack", testMember)

	// From now on, the owner's URL on the drive of Betty is the domain of an
	// instance of this stack: there is no proxy request.
	bettySharing, err := sharing.FindSharing(env.betty, driveID)
	require.NoError(t, err)
	bettySharing.Members[0].Instance = "http://" + env.acme.Domain
	require.NoError(t, couchdb.UpdateDoc(env.betty, bettySharing))
	t.Run("MemberOfTheSameStack", testMember)

	t.Run("VisitorOfALinkOnAFolder", func(t *testing.T) {
		code, throughLink := link(t, "folder", dirID)
		r := captureReader{t: t, client: eA, token: code, files: "/files"}
		testReads(t, r, visitor, throughLink)
		testTemporaryLink(t, r, visitor, throughLink)
		r.get("/notes/"+noteID, nil)
		requireEvent(t, capture.Opened, noteID, visitor, throughLink)
		r.get(driveRoute+"/"+subDirID, nil)
		assert.Empty(t, events(t), "the public page has given the opening of the link")
		for _, listing := range []string{dirID, dirID + "/relationships/contents", imageID} {
			testThumbnails(t, eA, r.thumbnails("/files/"+listing, imageID), visitor, throughLink)
		}
	})

	t.Run("VisitorOfALinkOnAnAlbum", func(t *testing.T) {
		code, throughLink := linkWith(t, "album", permission.Set{
			{Type: albums, Verbs: permission.Verbs(permission.GET), Values: []string{"album"}},
			{Type: consts.Files, Verbs: permission.Verbs(permission.GET), Selector: "referenced_by", Values: []string{albums + "/album"}},
		})
		r := captureReader{t: t, client: eA, token: code}
		testThumbnails(t, eA, r.thumbnails("/data/"+albums+"/album/relationships/references", imageID), visitor, throughLink)
	})

	t.Run("VisitorOfALinkOnAllTheFiles", func(t *testing.T) {
		code, throughLink := linkWith(t, "whole", permission.Set{{Type: consts.Files, Verbs: permission.Verbs(permission.GET, permission.POST)}})
		r := captureReader{t: t, client: eA, token: code}
		for _, search := range [][2]string{
			{"/files/_all_docs", fmt.Sprintf(`{"keys": [%q]}`, imageID)},
			{"/files/_find", fmt.Sprintf(`{"selector": {"dir_id": %q}}`, dirID)},
			{"/files/_find", fmt.Sprintf(`{"selector": {"dir_id": %q}, "fields": ["name"]}`, dirID)},
		} {
			testThumbnails(t, eA, r.search(search[0], search[1], imageID), visitor, throughLink)
		}
	})

	t.Run("VisitorOfALinkOnAnImage", func(t *testing.T) {
		code, _ := link(t, "image", imageID)
		r := captureReader{t: t, client: eA, token: code}
		r.get(r.thumbnails("/files/"+imageID, imageID)["large"].(string), nil)
		assert.Empty(t, events(t), "the public page has given the opening of the link")
	})

	t.Run("VisitorOfALinkOnAFile", func(t *testing.T) {
		code, throughLink := link(t, "file", fileID)
		r := captureReader{t: t, client: eA, token: code, files: "/files"}
		path := r.prepare("/downloads", url.Values{"Id": {fileID}}, "")
		for _, content := range []string{"/files/download/" + fileID, path} {
			r.get(content, nil)
			assert.Empty(t, events(t), "the public page has given the opening of the link")
			r.get(content, download)
			requireEvent(t, capture.Downloaded, fileID, visitor, throughLink)
		}
	})

	t.Run("Owner", func(t *testing.T) {
		r := captureReader{t: t, client: eA, token: acmeToken, files: "/files"}
		testReads(t, r, owner, capture.Via{})
		r.get(r.prepare("/downloads", url.Values{"Id": {fileID}}, ""), download)
		r.get(r.thumbnails("/files/"+dirID, imageID)["large"].(string), nil)
		assert.Empty(t, events(t), "nobody is kept for a secret of the owner")
	})

	t.Run("PagesOfAFile", func(t *testing.T) {
		r := captureReader{t: t, client: eA, token: acmeToken, files: "/files"}
		r.prepare("/archive", nil, archiveOf(fmt.Sprintf(`"pages": [{"id": %q, "page": 1}, {"id": %q, "page": 2}]`, fileID, fileID)))
		requireEvent(t, capture.Downloaded, fileID, owner, capture.Via{})
	})

	t.Run("OldVersion", func(t *testing.T) {
		w := captureWriter{t, eA, acmeToken, "/files"}
		w.overwrite(fileID, "bar")
		events(t)
		versionID := w.send("GET", "/files/"+fileID, nil, "", "").Status(200).
			JSON(httpexpect.ContentOpts{MediaType: jsonAPIContentType}).
			Object().Path("$.data.relationships.old_versions.data[0].id").String().NotEmpty().Raw()
		r := captureReader{t: t, client: eB, token: bettyToken, files: driveRoute}
		r.get(driveRoute+"/download/"+versionID, download)
		r.get(r.prepare("/downloads", url.Values{"VersionId": {versionID}}, ""), download)
		assert.Empty(t, events(t))
	})
}
