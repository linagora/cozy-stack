package sharing

import (
	"errors"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/shortcut"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	errReadFailure    = errors.New("read failure")
	errDestroyFailure = errors.New("destroy failure")
)

// failingFS fails to read the files listed in failRead, and to destroy the
// files listed in failDestroy.
type failingFS struct {
	vfs.VFS
	failRead    map[string]bool
	failDestroy map[string]bool
}

func (fs *failingFS) FileByID(fileID string) (*vfs.FileDoc, error) {
	if fs.failRead[fileID] {
		return nil, errReadFailure
	}
	return fs.VFS.FileByID(fileID)
}

func (fs *failingFS) DestroyFile(doc *vfs.FileDoc) error {
	if fs.failDestroy[doc.DocID] {
		return errDestroyFailure
	}
	return fs.VFS.DestroyFile(doc)
}

// createReferencedShortcut creates a shortcut file, in the root directory,
// referenced by the sharing.
func createReferencedShortcut(t *testing.T, inst *instance.Instance, s *Sharing, name string) *vfs.FileDoc {
	t.Helper()
	body := shortcut.Generate("https://example.net/")
	doc, err := vfs.NewFileDoc(name, consts.RootDirID, int64(len(body)), nil, consts.ShortcutMimeType, "shortcut", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	doc.AddReferencedBy(s.DocReference())
	require.NoError(t, createShortcutFile(inst.VFS(), doc, body))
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
		fs := &failingFS{VFS: inst.VFS(), failDestroy: map[string]bool{shortcutID: true}}

		parentID, err := s.cleanShortcutWithFS(inst, fs)

		assert.ErrorIs(t, err, errDestroyFailure)
		assert.Equal(t, consts.RootDirID, parentID)
		assertFileKept(t, inst, shortcutID)
		assertFileDestroyed(t, inst, other.ID())
		assert.Equal(t, shortcutID, s.ShortcutID)
		assert.Equal(t, shortcutID, storedShortcutID(t, inst, s))
	})

	t.Run("reading the shortcut by ID fails", func(t *testing.T) {
		owner, inst := setupTwoTestInstances(t)
		_, s := setupAcceptedDrive(t, owner, inst)
		shortcutID := s.ShortcutID
		fs := &failingFS{VFS: inst.VFS(), failRead: map[string]bool{shortcutID: true}}

		_, err := s.cleanShortcutWithFS(inst, fs)

		assert.ErrorIs(t, err, errReadFailure)
		assertFileKept(t, inst, shortcutID)
		assert.Equal(t, shortcutID, s.ShortcutID)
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
		fs := &failingFS{VFS: inst.VFS(), failDestroy: map[string]bool{first.ID(): true}}

		parentID, err := s.cleanShortcutWithFS(inst, fs)

		assert.ErrorIs(t, err, errDestroyFailure)
		assert.Equal(t, consts.RootDirID, parentID)
		assertFileDestroyed(t, inst, shortcutID)
		assertFileKept(t, inst, first.ID())
		assertFileDestroyed(t, inst, second.ID())
		assert.Empty(t, s.ShortcutID)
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
		assert.Empty(t, s.ShortcutID)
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
