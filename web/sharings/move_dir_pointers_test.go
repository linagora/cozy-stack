package sharings_test

import (
	"sync"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The route that takes a folder out of a drive within the instance of its
// owner: the pointers below it leave the drive without being written.
func TestMovingAFolderOutOfADriveByTheRouteTellsItsPointers(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	env := setupSharedDrivesEnv(t)
	eA, _, _ := env.createClients(t)

	var mu sync.Mutex
	var moved []string
	prev := vfs.DirChanged
	vfs.DirChanged = func(db prefixer.Prefixer, olddoc, newdoc *vfs.DirDoc) {
		mu.Lock()
		moved = append(moved, newdoc.ID())
		mu.Unlock()
		prev(db, olddoc, newdoc)
	}
	t.Cleanup(func() { vfs.DirChanged = prev })

	fs := env.acme.VFS()
	hr := createDirectory(t, eA, env.productDirID, "HR", env.acmeToken)
	doc, err := vfs.NewFileDoc("Salaries.docs-note", hr, 0, nil, "application/vnd.twake.docs", "", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	doc.Metadata = vfs.Metadata{"externalId": "doc-salaries"}
	f, err := fs.CreateFile(doc, nil)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	before := time.Now()
	time.Sleep(10 * time.Millisecond)

	postMove(t, eA, env.acmeToken, `{
		"source": {"instance": "https://`+env.acme.Domain+`", "sharing_id": "`+env.firstSharingID+`", "dir_id": "`+hr+`"},
		"dest": {"dir_id": "`+env.outsideOfShareID+`"}
	}`)

	assert.Contains(t, moved, hr, "the move of the folder reaches the hook of the VFS")
	after, err := fs.FileByID(doc.ID())
	require.NoError(t, err)
	assert.True(t, after.CozyMetadata != nil && after.CozyMetadata.UpdatedAt.After(before),
		"the pointer that left the drive is written, so that a sync read before leaves it alone")
}
