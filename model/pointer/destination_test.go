package pointer

import (
	"os"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

// Returning a candidate is not the same as resolving the requested directory.
type folderLookup struct {
	vfs.VFS
	dir *vfs.DirDoc
}

func (f folderLookup) DirByPath(string) (*vfs.DirDoc, error) { return f.dir, nil }

func TestNamedFolderRejectsAnUnverifiedDirectory(t *testing.T) {
	exact := vfs.DirDoc{DocID: "directory-id", Type: consts.DirType, DirID: consts.RootDirID, Fullpath: "/Notes", DocName: "Notes"}
	for name, change := range map[string]func(*vfs.DirDoc){
		"different path":   func(d *vfs.DirDoc) { d.Fullpath = "/Other" },
		"different name":   func(d *vfs.DirDoc) { d.DocName = "Other" },
		"different parent": func(d *vfs.DirDoc) { d.DirID = "other-parent-id" },
		"missing identity": func(d *vfs.DirDoc) { d.DocID = "" },
	} {
		t.Run(name, func(t *testing.T) {
			dir := exact
			change(&dir)
			resolved, err := resolveNamedFolder(folderLookup{dir: &dir}, "Notes")
			require.ErrorIs(t, err, errDefinitive)
			require.Nil(t, resolved)
		})
	}
}

type missedFirstLookup struct {
	vfs.VFS
	missed bool
}

func (fs *missedFirstLookup) DirByPath(pathname string) (*vfs.DirDoc, error) {
	if !fs.missed {
		fs.missed = true
		return nil, os.ErrNotExist
	}
	return fs.VFS.DirByPath(pathname)
}

func TestNamedFolderRechecksTheDirectoryAfterAConflict(t *testing.T) {
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	fs := inst.VFS()
	existing, err := vfs.MkdirAll(fs, "/Notes")
	require.NoError(t, err)

	// Model a lookup before the other writer finished; the creation conflict
	// and the subsequent directory lookup are against the real VFS.
	dir, err := resolveNamedFolder(&missedFirstLookup{VFS: fs}, "Notes")
	require.NoError(t, err)
	require.Equal(t, existing.ID(), dir.ID())
	require.Equal(t, "/Notes", dir.Fullpath)
}

func TestEnsureReusesTheExactNamedRootChild(t *testing.T) {
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	fs := inst.VFS()
	batch := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Café"}
	var firstDirID string
	for _, name := range []string{"One", "Two"} {
		file, err := Ensure(inst, batch, &Item{ExternalID: name, Name: name + ".docs-note", AsOf: time.Now().UTC()}, nil)
		require.NoError(t, err)
		stored, err := fs.FileByID(file.ID())
		require.NoError(t, err)
		child, err := fs.DirByPath("/Café")
		require.NoError(t, err)
		require.Equal(t, consts.RootDirID, child.DirID)
		require.Equal(t, child.ID(), stored.DirID)
		if firstDirID == "" {
			firstDirID = child.ID()
		}
		require.Equal(t, firstDirID, child.ID())
	}
}
