package sharings_test

import (
	"fmt"
	"sync"
	"testing"

	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/gavv/httpexpect/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A member who writes in a shared drive reaches the instance of the owner by
// the proxy: the file events name the member besides the owner.
func TestAWriteOfAMemberInASharedDriveNamesTheMember(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	env := setupSharedDrivesEnv(t)
	eA, eB, _ := env.createClients(t)

	var mu sync.Mutex
	authors := map[string]*vfs.Author{}
	prev := vfs.FileChanged
	vfs.FileChanged = func(db prefixer.Prefixer, olddoc, newdoc *vfs.FileDoc) {
		if olddoc == nil && newdoc != nil {
			mu.Lock()
			authors[newdoc.DocName] = newdoc.Author()
			mu.Unlock()
		}
		prev(db, olddoc, newdoc)
	}
	t.Cleanup(func() { vfs.FileChanged = prev })

	eB.POST("/sharings/drives/"+env.firstSharingID+"/"+env.productDirID).
		WithQuery("Name", "by-betty.txt").WithQuery("Type", "file").
		WithHeader("Content-Type", "text/plain").
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		WithBytes([]byte("foo")).Expect().Status(201)
	eA.POST("/files/"+env.productDirID).
		WithQuery("Name", "by-owner.txt").WithQuery("Type", "file").
		WithHeader("Content-Type", "text/plain").
		WithHeader("Authorization", "Bearer "+env.acmeToken).
		WithBytes([]byte("foo")).Expect().Status(201)

	mu.Lock()
	defer mu.Unlock()
	require.Contains(t, authors, "by-betty.txt")
	require.NotNil(t, authors["by-betty.txt"], "the write of the member names the member")
	assert.Equal(t, "betty@example.net", authors["by-betty.txt"].Email)
	assert.NotEmpty(t, authors["by-betty.txt"].Instance, "the instance of the member in the sharing")
	require.Contains(t, authors, "by-owner.txt")
	assert.Nil(t, authors["by-owner.txt"], "the write of the owner names no author")
}

// On one stack, the proxy calls the handler of the owner without HTTP: a
// write, a rename and a trash of the member still name the member.
func TestAGestureOfAMemberThroughTheSameStackNamesTheMember(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	env := setupSharedDrivesEnv(t)
	_, eB, _ := env.createClients(t)

	// Betty's copy points to the owner's domain: the request takes the shortcut
	bettySharing, err := sharing.FindSharing(env.betty, env.firstSharingID)
	require.NoError(t, err)
	bettySharing.Members[0].Instance = "http://" + env.acme.Domain
	require.NoError(t, couchdb.UpdateDoc(env.betty, bettySharing))

	var mu sync.Mutex
	authors := map[string]*vfs.Author{}
	prev := vfs.FileChanged
	vfs.FileChanged = func(db prefixer.Prefixer, olddoc, newdoc *vfs.FileDoc) {
		if newdoc != nil {
			key := newdoc.DocName
			if newdoc.Trashed {
				key = "trashed"
			}
			mu.Lock()
			authors[key] = newdoc.Author()
			mu.Unlock()
		}
		prev(db, olddoc, newdoc)
	}
	t.Cleanup(func() { vfs.FileChanged = prev })

	base := "/sharings/drives/" + env.firstSharingID + "/"
	id := eB.POST(base+env.productDirID).
		WithQuery("Name", "gesture.txt").WithQuery("Type", "file").
		WithHeader("Content-Type", "text/plain").
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		WithBytes([]byte("foo")).Expect().Status(201).
		JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object().Path("$.data.id").String().Raw()
	eB.PATCH(base+id).
		WithHeader("Content-Type", "application/vnd.api+json").
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		WithBytes([]byte(fmt.Sprintf(`{"data":{"type":"io.cozy.files","id":%q,"attributes":{"name":"renamed.txt"}}}`, id))).
		Expect().Status(200)
	eB.DELETE(base+id).
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		Expect().Status(200)

	mu.Lock()
	defer mu.Unlock()
	for _, key := range []string{"gesture.txt", "renamed.txt", "trashed"} {
		require.Contains(t, authors, key)
		require.NotNil(t, authors[key], "%s names the member", key)
		assert.Equal(t, "betty@example.net", authors[key].Email, key)
	}
}
