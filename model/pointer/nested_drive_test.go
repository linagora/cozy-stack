package pointer

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/stretchr/testify/require"
)

// R4: a pointer trashed from drive A is not restored into a folder that is
// now in A and in a drive B made inside it: it would show in B.
func TestADriveRestoreDoesNotAddADrive(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	ownedDrive(t, inst)
	sub, err := vfs.Mkdir(fs, "/Team/Sub", nil)
	require.NoError(t, err)
	file := pointerFile(t, inst, sub.ID(), "Plan.docs-note", "doc")
	trashedAt := time.Now().UTC()
	require.NoError(t, deliver(batchOf(commandOf(inst, OpTrash, "doc", trashedAt, `,"scope":"drive"`))))
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true, Description: "B",
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{sub.ID()}}}}))

	require.NoError(t, deliver(batchOf(commandOf(inst, OpRestore, "doc", trashedAt.Add(time.Second), `,"scope":"drive"`))))
	stored, err := fs.FileByID(file.ID())
	require.NoError(t, err)
	require.True(t, stored.Trashed, "it stays in the trash rather than show in drive B")
}

// R10: a personal folder trashed with an active drive inside: the pointers
// under the root of that drive are in no known place, not personal, so a
// personal remove leaves them.
func TestAPointerUnderADriveInATrashedPersonalFolderIsInNoKnownPlace(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	outer, err := vfs.Mkdir(fs, "/Outer", nil)
	require.NoError(t, err)
	team, err := vfs.Mkdir(fs, "/Outer/Team", nil)
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true, Description: "Team",
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{team.ID()}}}}))
	nested := pointerFile(t, inst, team.ID(), "Plan.docs-note", "doc")
	outer, err = fs.DirByID(outer.ID())
	require.NoError(t, err)
	_, err = vfs.TrashDir(fs, outer)
	require.NoError(t, err)

	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	stored, err := fs.FileByID(nested.ID())
	require.NoError(t, err)
	place, err := r.placementOf(stored)
	require.NoError(t, err)
	require.Equal(t, placeUnknown, place)

	require.NoError(t, deliver(batchOf(commandOf(inst, OpRemove, "doc", time.Now().UTC(), ""))))
	_, err = fs.FileByID(nested.ID())
	require.NoError(t, err, "a personal remove leaves the pointer of the nested drive")
}

// The root of a drive trashed, which revokes the drive: its trace names the
// drive, read before the revocation, not the personal place of its parent,
// so a personal remove leaves the pointers under it.
func TestThePointersOfATrashedDriveRootAreNotPersonal(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	_, root := ownedDrive(t, inst)
	file := pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc")
	root, err := fs.DirByID(root.ID())
	require.NoError(t, err)
	trashed, err := vfs.TrashDir(fs, root)
	require.NoError(t, err)
	require.NotEqual(t, vfs.TrashedFromPersonal, trashed.TrashedFrom)

	require.NoError(t, deliver(batchOf(commandOf(inst, OpRemove, "doc", time.Now().UTC(), ""))))
	_, err = fs.FileByID(file.ID())
	require.NoError(t, err, "a personal remove leaves the pointer of the drive")
}
