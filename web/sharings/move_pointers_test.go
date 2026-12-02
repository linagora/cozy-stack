package sharings_test

import (
	"sync"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fileChange struct {
	domain     string
	olddoc     *vfs.FileDoc
	newdoc     *vfs.FileDoc
	movedTo    *vfs.FileRef
	movedFrom  *vfs.FileRef
	copiedFrom *vfs.FileRef
}

func TestMovingPointersBetweenInstancesKeepsThem(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	env := setupSharedDrivesEnv(t)
	_, eB, _ := env.createClients(t)

	var mu sync.Mutex
	var changes []fileChange
	prev := vfs.FileChanged
	vfs.FileChanged = func(db prefixer.Prefixer, olddoc, newdoc *vfs.FileDoc) {
		c := fileChange{domain: db.DomainName(), olddoc: olddoc, newdoc: newdoc}
		if olddoc != nil {
			c.movedTo = olddoc.MovedTo()
		}
		if newdoc != nil {
			c.movedFrom, c.copiedFrom = newdoc.MovedFrom(), newdoc.CopiedFrom()
		}
		mu.Lock()
		changes = append(changes, c)
		mu.Unlock()
		prev(db, olddoc, newdoc)
	}
	t.Cleanup(func() { vfs.FileChanged = prev })

	pointer := func(inst *instance.Instance, dirID, name, externalID string) *vfs.FileDoc {
		doc, err := vfs.NewFileDoc(name, dirID, 0, nil, "application/vnd.twake.docs", "", time.Now(), false, false, false, nil)
		require.NoError(t, err)
		doc.Metadata = vfs.Metadata{"externalId": externalID, "externalRole": "owner", "externalAsOf": "2026-11-27T10:00:00Z"}
		f, err := inst.VFS().CreateFile(doc, nil)
		require.NoError(t, err)
		require.NoError(t, f.Close())
		return doc
	}
	arrival := func(inst *instance.Instance, dirID, name string) *vfs.FileDoc {
		t.Helper()
		dir, err := inst.VFS().DirByID(dirID)
		require.NoError(t, err)
		doc, err := inst.VFS().FileByPath(dir.Fullpath + "/" + name)
		require.NoError(t, err)
		return doc
	}
	reset := func() { mu.Lock(); changes = nil; mu.Unlock() }
	to := `"dest": {"instance": "https://` + env.acme.Domain + `", "sharing_id": "` + env.firstSharingID + `", "dir_id": "` + env.productDirID + `"}`

	t.Run("AMovedFilePointsToItsDocument", func(t *testing.T) {
		reset()
		src := pointer(env.betty, consts.RootDirID, "moved.docs-note", "doc-moved")
		postMove(t, eB, env.bettyToken, `{"source": {"file_id": "`+src.ID()+`"}, `+to+`}`)

		moved := arrival(env.acme, env.productDirID, "moved.docs-note")
		assert.Equal(t, "doc-moved", moved.Metadata["externalId"])
		assert.Equal(t, "owner", moved.Metadata["externalRole"])
		assert.NotContains(t, moved.Metadata, "externalAsOf", "the asOf is the one of the commands on the source")
		assert.NotContains(t, moved.Metadata, "externalCopyOf")
		var sawMove, sawArrival bool
		for _, c := range changes {
			if c.newdoc == nil && c.olddoc.ID() == src.ID() {
				sawMove = c.movedTo != nil && c.movedTo.ID == moved.ID()
			}
			if c.olddoc == nil && c.newdoc.ID() == moved.ID() {
				sawArrival = c.movedFrom != nil
			}
		}
		assert.True(t, sawMove, "the source is destroyed as a move")
		assert.True(t, sawArrival, "the arrival is marked, so that it is no creation")
	})

	t.Run("ACopiedFileIsMarkedAsACopy", func(t *testing.T) {
		reset()
		src := pointer(env.betty, consts.RootDirID, "copied.docs-note", "doc-copied")
		postMove(t, eB, env.bettyToken, `{"source": {"file_id": "`+src.ID()+`"}, `+to+`, "copy": true}`)

		copied := arrival(env.acme, env.productDirID, "copied.docs-note")
		assert.Equal(t, "doc-copied", copied.Metadata["externalId"])
		assert.Equal(t, src.ID(), copied.Metadata["externalCopyOf"])
		assert.NotContains(t, copied.Metadata, "externalAsOf")
		_, err := env.betty.VFS().FileByID(src.ID())
		assert.NoError(t, err, "the source of a copy stays")
	})

	t.Run("AMovedFolderKeepsItsPointersAndTellsTheMove", func(t *testing.T) {
		reset()
		dir, err := vfs.MkdirAll(env.betty.VFS(), "/Projects")
		require.NoError(t, err)
		src := pointer(env.betty, dir.ID(), "inside.docs-note", "doc-inside")
		postMove(t, eB, env.bettyToken, `{"source": {"dir_id": "`+dir.ID()+`"}, `+to+`}`)

		newDir, err := env.acme.VFS().DirByPath("/" + env.rootDirName + "/Product/Projects")
		require.NoError(t, err)
		moved := arrival(env.acme, newDir.ID(), "inside.docs-note")
		assert.Equal(t, "doc-inside", moved.Metadata["externalId"])
		var sawMove bool
		for _, c := range changes {
			if c.newdoc == nil && c.olddoc.ID() == src.ID() {
				sawMove = c.movedTo != nil && c.movedTo.ID == moved.ID()
			}
		}
		assert.True(t, sawMove, "the pointer destroyed at the source is told as a move, not as a deletion")
	})

	// The file leaves the instance of the owner of the drive: the move is the
	// one of the member, never of the owner
	t.Run("AMoveOutOfTheDriveOfSomeoneElseNamesTheMember", func(t *testing.T) {
		src := pointer(env.acme, env.productDirID, "taken-out.docs-note", "doc-taken-out")
		reset()
		from := `"source": {"instance": "https://` + env.acme.Domain + `", "sharing_id": "` + env.firstSharingID + `", "file_id": "` + src.ID() + `"}`
		postMove(t, eB, env.bettyToken, `{`+from+`, "dest": {"dir_id": "`+consts.RootDirID+`"}}`)

		var author *vfs.Author
		var sawMove bool
		for _, c := range changes {
			if c.newdoc == nil && c.olddoc.ID() == src.ID() {
				sawMove, author = c.movedTo != nil, c.olddoc.Author()
			}
		}
		require.True(t, sawMove, "the source is destroyed as a move")
		require.NotNil(t, author, "the move names who made it")
		assert.Equal(t, "betty@example.net", author.Email)
		assert.Contains(t, author.Instance, env.betty.Domain)
	})
}
