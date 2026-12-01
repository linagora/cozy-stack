package sharing

import (
	"testing"

	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPathRoots(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()

	mkdir := func(name string) *vfs.DirDoc {
		dir, err := vfs.MkdirAll(inst.VFS(), name)
		require.NoError(t, err)
		return dir
	}
	drive := mkdir("/Private/Drive")
	nested := mkdir("/Private/Drive/Nested")
	lookalike := mkdir("/Private/DriveX")
	outside := mkdir("/Private/Outside")

	s := &Sharing{Drive: true, Owner: true, Rules: []Rule{{DocType: consts.Files, Values: []string{drive.ID()}}}}
	require.NoError(t, couchdb.CreateDoc(inst, s))

	perm := func(typ, sourceID string, ids ...string) *permission.Permission {
		return &permission.Permission{Type: typ, SourceID: sourceID, Permissions: permission.Set{
			{Type: consts.Files, Verbs: permission.Verbs(permission.GET), Values: ids},
		}}
	}
	// limited gives the drive as a request made with this permission sees it
	limited := func(p *permission.Permission) *Sharing {
		found, err := FindSharing(inst, s.SID)
		require.NoError(t, err)
		found.LoadDriveRootPathOnUse(inst)
		found.LimitDrivePaths(p)
		return found
	}

	t.Run("PreviewInTheDrive", func(t *testing.T) {
		got := limited(perm(permission.TypeSharePreview, "", nested.ID()))
		assert.Equal(t, "/Nested/a", got.DriveRelativePath("/Private/Drive/Nested/a"))
		assert.Empty(t, got.DriveRelativePath("/Private/Drive/b"))
		assert.Equal(t, "/Private/Drive/Nested/a", vfs.ResolvePathUnderRoot(got.driveRootPath, "/Nested/a"))
	})

	t.Run("PreviewOutOfTheDrive", func(t *testing.T) {
		for _, dir := range []*vfs.DirDoc{lookalike, outside} {
			got := limited(perm(permission.TypeSharePreview, "", dir.ID()))
			assert.Empty(t, got.DriveRelativePath(dir.Fullpath), dir.Fullpath)
			assert.Empty(t, got.DriveRelativePath(dir.Fullpath+"/a"), dir.Fullpath)
		}
	})

	source := consts.Sharings + "/" + s.SID
	t.Run("InteractOnTheDriveRoot", func(t *testing.T) {
		scope, err := ResolveFilePaths(inst, perm(permission.TypeShareInteract, source, drive.ID()))
		require.NoError(t, err)
		assert.Equal(t, []vfs.LinkRoot{{ID: drive.ID(), Path: "/Private/Drive"}}, scope.Roots)
		assert.Equal(t, "/Drive/a", scope.Relative("/Private/Drive/a"))
		// The routes that only have the drive must show the same path
		assert.Equal(t, "/Drive/a", scope.Drive.DriveRelativePath("/Private/Drive/a"))
	})

	t.Run("InteractElsewhere", func(t *testing.T) {
		for name, p := range map[string]*permission.Permission{
			"another ID":      perm(permission.TypeShareInteract, source, outside.ID()),
			"missing sharing": perm(permission.TypeShareInteract, consts.Sharings+"/missing", drive.ID()),
			"no sharing":      perm(permission.TypeShareInteract, "", drive.ID()),
		} {
			scope, err := ResolveFilePaths(inst, p)
			require.NoError(t, err, name)
			assert.NotNil(t, scope.Roots, name)
			assert.Empty(t, scope.Roots, name)
			if scope.Drive != nil {
				assert.Empty(t, scope.Drive.DriveRelativePath("/Private/Outside/a"), name)
			}
		}
	})

	t.Run("DeletedRoot", func(t *testing.T) {
		require.NoError(t, couchdb.DeleteDoc(inst, drive))
		for _, typ := range []string{permission.TypeShareByLink, permission.TypeSharePreview, permission.TypeShareInteract} {
			scope, err := ResolveFilePaths(inst, perm(typ, source, drive.ID()))
			require.NoError(t, err, typ)
			assert.NotNil(t, scope.Roots, typ)
			assert.Empty(t, scope.Roots, typ)
			assert.Empty(t, scope.Relative("/Private/Drive/a"), typ)
		}
	})
}
