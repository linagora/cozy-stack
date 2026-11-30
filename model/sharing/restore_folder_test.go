package sharing

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The members of a drive are authorized on RestoreFolder, so it must be the
// folder where the file is really restored.
func TestRestoreFolderIsWhereTheFileIsRestored(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	fs := inst.VFS()

	// mkfile creates /<name>/A/file, and puts A in the trash.
	mkfile := func(t *testing.T, name string) (*vfs.DirDoc, *vfs.FileDoc) {
		dir, err := vfs.MkdirAll(fs, "/"+name+"/A")
		require.NoError(t, err)
		file, err := vfs.NewFileDoc("file", dir.ID(), 0, nil, "text/plain", "text", time.Now(), false, false, false, nil)
		require.NoError(t, err)
		f, err := fs.CreateFile(file, nil)
		require.NoError(t, err)
		require.NoError(t, f.Close())
		dir, err = vfs.TrashDir(fs, dir)
		require.NoError(t, err)
		file, err = fs.FileByID(file.ID())
		require.NoError(t, err)
		return dir, file
	}

	t.Run("restore path outside of the trash", func(t *testing.T) {
		dir, file := mkfile(t, "outside")
		dir, err := vfs.RestoreDir(fs, dir)
		require.NoError(t, err)
		file, err = fs.FileByID(file.ID())
		require.NoError(t, err)
		file, err = vfs.TrashFile(fs, file)
		require.NoError(t, err)

		folder, err := RestoreFolder(fs, nil, file)
		require.NoError(t, err)
		assert.Equal(t, dir.ID(), folder.ID())
		file, err = vfs.RestoreFile(fs, file)
		require.NoError(t, err)
		assert.Equal(t, folder.ID(), file.DirID)
	})

	for _, state := range []string{"trashed", "restored", "destroyed"} {
		t.Run("restore path in a folder "+state, func(t *testing.T) {
			dir, file := mkfile(t, state)
			file.Trashed = false
			require.NoError(t, couchdb.UpdateDoc(inst, file))
			file, err := vfs.TrashFile(fs, file)
			require.NoError(t, err)
			switch state {
			case "restored":
				_, err = vfs.RestoreDir(fs, dir)
			case "destroyed":
				err = fs.DestroyDirAndContent(dir, fs.EnsureErased)
			}
			require.NoError(t, err)

			// The root of the instance is in no sharing scope.
			_, err = RestoreFolder(fs, nil, file)
			assert.Equal(t, ErrNoRestoreFolder, err)
			file, err = vfs.RestoreFile(fs, file)
			require.NoError(t, err)
			assert.Equal(t, consts.RootDirID, file.DirID)
		})
	}

	t.Run("restore path of the trashed root in the trash", func(t *testing.T) {
		dir, file := mkfile(t, "nested")
		dir.RestorePath = vfs.TrashDirName + "/gone"
		require.NoError(t, couchdb.UpdateDoc(inst, dir))

		_, err := RestoreFolder(fs, nil, file)
		assert.Equal(t, ErrNoRestoreFolder, err)
		file, err = vfs.RestoreFile(fs, file)
		require.NoError(t, err)
		assert.Equal(t, consts.RootDirID, file.DirID)
	})
}
