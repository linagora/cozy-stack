package sharing

import (
	"errors"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var errDestroyFailure = errors.New("destroy failure")

// failingDestroyFS fails to destroy the files listed in failIDs.
type failingDestroyFS struct {
	vfs.VFS
	failIDs map[string]bool
}

func (fs *failingDestroyFS) DestroyFile(doc *vfs.FileDoc) error {
	if fs.failIDs[doc.DocID] {
		return errDestroyFailure
	}
	return fs.VFS.DestroyFile(doc)
}

// createReferencedShortcut creates a shortcut file, in the root directory,
// referenced by the sharing.
func createReferencedShortcut(t *testing.T, inst *instance.Instance, s *Sharing, name string) *vfs.FileDoc {
	t.Helper()
	doc, err := vfs.NewFileDoc(name, consts.RootDirID, -1, nil, consts.ShortcutMimeType, "shortcut", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	doc.AddReferencedBy(s.DocReference())
	f, err := inst.VFS().CreateFile(doc, nil)
	require.NoError(t, err)
	_, err = f.Write([]byte("[InternetShortcut]\nURL=https://example.net/\n"))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	return doc
}

func assertFileDestroyed(t *testing.T, inst *instance.Instance, fileID string) {
	t.Helper()
	_, err := inst.VFS().FileByID(fileID)
	assert.Error(t, err, "file %s should be destroyed", fileID)
}

func assertFileKept(t *testing.T, inst *instance.Instance, fileID string) {
	t.Helper()
	_, err := inst.VFS().FileByID(fileID)
	assert.NoError(t, err, "file %s should be kept", fileID)
}

func storedShortcutID(t *testing.T, inst *instance.Instance, s *Sharing) string {
	t.Helper()
	stored, err := FindSharing(inst, s.SID)
	require.NoError(t, err)
	return stored.ShortcutID
}

func TestCleanShortcutID(t *testing.T) {
	t.Run("destroying the shortcut by ID fails", func(t *testing.T) {
		owner, inst := setupTwoTestInstances(t)
		_, s := setupAcceptedDrive(t, owner, inst)
		shortcutID := s.ShortcutID
		other := createReferencedShortcut(t, inst, s, "other.url")
		fs := &failingDestroyFS{VFS: inst.VFS(), failIDs: map[string]bool{shortcutID: true}}

		parentID, err := s.cleanShortcutWithFS(inst, fs)

		assert.ErrorIs(t, err, errDestroyFailure)
		assert.Equal(t, consts.RootDirID, parentID)
		assertFileKept(t, inst, shortcutID)
		assertFileDestroyed(t, inst, other.ID())
		assert.Equal(t, shortcutID, storedShortcutID(t, inst, s))
	})

	t.Run("destroying a referenced shortcut fails", func(t *testing.T) {
		owner, inst := setupTwoTestInstances(t)
		_, s := setupAcceptedDrive(t, owner, inst)
		shortcutID := s.ShortcutID
		first := createReferencedShortcut(t, inst, s, "first.url")
		second := createReferencedShortcut(t, inst, s, "second.url")
		// The view sorts the referenced files by ID: fail on the first one.
		if second.ID() < first.ID() {
			first, second = second, first
		}
		fs := &failingDestroyFS{VFS: inst.VFS(), failIDs: map[string]bool{first.ID(): true}}

		parentID, err := s.cleanShortcutWithFS(inst, fs)

		assert.ErrorIs(t, err, errDestroyFailure)
		assert.Equal(t, consts.RootDirID, parentID)
		assertFileDestroyed(t, inst, shortcutID)
		assertFileKept(t, inst, first.ID())
		assertFileDestroyed(t, inst, second.ID())
		assert.Empty(t, storedShortcutID(t, inst, s))
	})

	t.Run("every shortcut is destroyed", func(t *testing.T) {
		owner, inst := setupTwoTestInstances(t)
		_, s := setupAcceptedDrive(t, owner, inst)
		shortcutID := s.ShortcutID
		other := createReferencedShortcut(t, inst, s, "other.url")

		parentID, err := s.cleanShortcutWithFS(inst, inst.VFS())

		require.NoError(t, err)
		assert.Equal(t, consts.RootDirID, parentID)
		assertFileDestroyed(t, inst, shortcutID)
		assertFileDestroyed(t, inst, other.ID())
		assert.Empty(t, storedShortcutID(t, inst, s))
	})

	t.Run("saving the sharing fails", func(t *testing.T) {
		owner, inst := setupTwoTestInstances(t)
		_, s := setupAcceptedDrive(t, owner, inst)
		shortcutID := s.ShortcutID
		stale := s.Clone().(*Sharing)
		s.Description = "Renamed projects"
		require.NoError(t, couchdb.UpdateDoc(inst, s))

		parentID, err := stale.cleanShortcutWithFS(inst, inst.VFS())

		assert.True(t, couchdb.IsConflictError(err), "expected a conflict, got %v", err)
		assert.Equal(t, consts.RootDirID, parentID)
		assertFileDestroyed(t, inst, shortcutID)
	})
}
