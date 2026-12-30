package pointer

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

func TestHasPersonalPointer(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	// Where the stack consumes the commands, a trashed folder gets its trace.
	conf := config.GetConfig()
	commands := conf.PointerCommands
	conf.PointerCommands = true
	t.Cleanup(func() { conf.PointerCommands = commands })
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	fs := inst.VFS()
	team, err := vfs.Mkdir(fs, "/Team", nil)
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{team.ID()}}}}))
	projects, err := vfs.Mkdir(fs, "/Projects", nil)
	require.NoError(t, err)
	lost, err := vfs.Mkdir(fs, "/Lost", nil)
	require.NoError(t, err)
	write := func(dirID, doc string) *vfs.FileDoc {
		file, err := vfs.NewFileDoc(doc+".docs-note", dirID, 0, nil, docsMime, "", time.Now(), false, false, false, nil)
		require.NoError(t, err)
		file.SetNewPointer(vfs.Pointer{ExternalID: doc})
		f, err := fs.CreateFile(file, nil)
		require.NoError(t, err)
		require.NoError(t, f.Close())
		return file
	}
	write(projects.ID(), "moved")
	_, err = vfs.TrashFile(fs, write(projects.ID(), "trashed"))
	require.NoError(t, err)
	write(team.ID(), "in-drive")
	_, err = vfs.TrashFile(fs, write(team.ID(), "trashed-from-drive"))
	require.NoError(t, err)
	fileRoot := write(projects.ID(), "file-drive-root")
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true, DriveRootType: sharing.DriveRootTypeFile,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{fileRoot.ID()}}}}))
	write(lost.ID(), "orphan")
	inFolder, err := vfs.Mkdir(fs, "/Projects/Q1", nil)
	require.NoError(t, err)
	write(inFolder.ID(), "in-trashed-folder")
	_, err = vfs.TrashDir(fs, inFolder)
	require.NoError(t, err)
	inDriveFolder, err := vfs.Mkdir(fs, "/Team/Q1", nil)
	require.NoError(t, err)
	write(inDriveFolder.ID(), "in-trashed-drive-folder")
	_, err = vfs.TrashDir(fs, inDriveFolder)
	require.NoError(t, err)
	require.NoError(t, couchdb.DeleteDoc(inst, lost))

	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	for doc, want := range map[string]bool{
		"moved":                   true,
		"trashed":                 true,
		"in-drive":                false,
		"trashed-from-drive":      false,
		"file-drive-root":         false,
		"orphan":                  true,
		"in-trashed-folder":       true,
		"in-trashed-drive-folder": false,
		"none":                    false,
	} {
		has, err := r.HasPersonalPointer(docsMime, doc)
		require.NoError(t, err, doc)
		require.Equal(t, want, has, doc)
	}
}
