package driveevents_test

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/driveevents"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A transient failure to read the drives, at the move of a folder, must not
// lose the events: the move is done, and nothing else would tell them.
func TestAFolderMoveTellsItsPointersAfterAFailedReadOfTheDrives(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	fs := inst.VFS()

	if job.SystemUnsafe() == nil {
		workers, err := job.GetWorkersList()
		require.NoError(t, err)
		require.NoError(t, job.SystemStart(job.NewMemBroker(), job.NewMemScheduler(), workers))
	}
	config.GetConfig().RabbitMQ.Enabled = true
	t.Cleanup(func() { config.GetConfig().RabbitMQ.Enabled = false })

	var mu sync.Mutex
	var moved []*driveevents.File
	t.Cleanup(driveevents.SetEmit(func(_ prefixer.Prefixer, eventType string, data any) {
		if eventType == driveevents.FileMoved {
			mu.Lock()
			moved = append(moved, data.(*driveevents.File))
			mu.Unlock()
		}
	}))

	root, err := vfs.MkdirAll(fs, "/Team")
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, &sharing.Sharing{
		SID: "drive-team", Drive: true, Active: true, Owner: true,
		Members: []sharing.Member{{Instance: "https://" + inst.Domain, Status: sharing.MemberStatusOwner}},
		Rules:   []sharing.Rule{{Title: "Team", DocType: consts.Files, Values: []string{root.ID()}}},
	}))
	plain, err := vfs.MkdirAll(fs, "/Plain")
	require.NoError(t, err)
	hr, err := vfs.Mkdir(fs, "/Team/HR", nil)
	require.NoError(t, err)
	doc, err := vfs.NewFileDoc("One.docs-note", hr.ID(), 0, nil, "application/vnd.twake.docs", "", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	doc.Metadata = vfs.Metadata{"externalId": "doc-1"}
	f, err := fs.CreateFile(doc, nil)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	real := driveevents.DriveRoots
	var calls atomic.Int32
	driveevents.DriveRoots = func(db prefixer.Prefixer) (map[string]string, error) {
		if calls.Add(1) == 1 {
			return nil, errors.New("couchdb is down")
		}
		return real(db)
	}
	t.Cleanup(func() { driveevents.DriveRoots = real })

	patch := &vfs.DocPatch{DirID: &plain.DocID}
	_, err = vfs.ModifyDirMetadata(fs, hr, patch)
	require.NoError(t, err)

	assert.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(moved) == 1
	}, 15*time.Second, 100*time.Millisecond, "the file.moved of the pointer goes out after the failure")
	mu.Lock()
	defer mu.Unlock()
	if len(moved) == 1 {
		assert.Equal(t, "drive-team", moved[0].From.DriveID)
		assert.Empty(t, moved[0].DriveID)
	}
}
