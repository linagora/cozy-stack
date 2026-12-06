package pointer

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Review: a drive pointer two folders below a folder put in the trash (the
// folders between have no RestorePath) still belongs to the drive; and once the
// trashed folder is itself in a folder put in the trash, too.
func TestZzNestedTrashedFoldersKeepTheDrivePointer(t *testing.T) {
	inst, b, team := ownedDrive(t)
	fs := inst.VFS()
	a, err := vfs.MkdirAll(fs, team.Fullpath+"/A")
	require.NoError(t, err)
	bdir, err := vfs.MkdirAll(fs, team.Fullpath+"/A/B")
	require.NoError(t, err)
	c, err := vfs.MkdirAll(fs, team.Fullpath+"/A/B/C")
	require.NoError(t, err)
	t0 := time.Now().UTC().Add(-time.Hour)
	_, err = Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "X", Name: "X.docs-note", DirID: c.ID(), Scope: ScopeDrive, AsOf: t0})
	require.NoError(t, err)
	ptr := pointersOf(t, inst, "X")
	require.Len(t, ptr, 1)
	// B first, then A: B keeps its own RestorePath inside the trash
	_, err = vfs.TrashDir(fs, bdir)
	require.NoError(t, err)
	_, err = vfs.TrashDir(fs, a)
	require.NoError(t, err)
	_, err = Apply(b, &Item{Op: OpRemove, Instance: inst.Domain, ExternalID: "X", AsOf: time.Now().UTC()})
	require.NoError(t, err)
	_, err = fs.FileByID(ptr[0].ID())
	assert.NoError(t, err, "the drive pointer must survive a personal remove")
	// A drive command still reaches it
	out, err := Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "X", Name: "Y.docs-note", Scope: ScopeDrive, OnlyIfExists: true, AsOf: time.Now().UTC().Add(time.Second)})
	require.NoError(t, err)
	t.Logf("drive ensure on the trashed pointer: %s", out)
}

// Review: a personal pointer in a personal folder, under a parent folder put in
// the trash, stays personal on an instance that owns a drive.
func TestZzNestedPersonalTrashedFolder(t *testing.T) {
	inst, b, _ := ownedDrive(t)
	fs := inst.VFS()
	p, err := vfs.MkdirAll(fs, "/Perso")
	require.NoError(t, err)
	q, err := vfs.MkdirAll(fs, "/Perso/Q")
	require.NoError(t, err)
	t0 := time.Now().UTC().Add(-time.Hour)
	_, err = Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "Z", Name: "Z.docs-note", DirID: q.ID(), AsOf: t0})
	require.NoError(t, err)
	_, err = vfs.TrashDir(fs, p)
	require.NoError(t, err)
	_, err = Apply(b, &Item{Op: OpRemove, Instance: inst.Domain, ExternalID: "Z", AsOf: time.Now().UTC()})
	require.NoError(t, err)
	assert.Empty(t, pointersOf(t, inst, "Z"), "a personal remove reaches the personal pointer")
}

// Review: only the top folder A is put in the trash; B and C below it keep no
// RestorePath, the lookup must climb two folders.
func TestZzTwoParentsWithoutRestorePath(t *testing.T) {
	inst, b, team := ownedDrive(t)
	fs := inst.VFS()
	a, err := vfs.MkdirAll(fs, team.Fullpath+"/A")
	require.NoError(t, err)
	c, err := vfs.MkdirAll(fs, team.Fullpath+"/A/B/C")
	require.NoError(t, err)
	_, err = Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "X", Name: "X.docs-note", DirID: c.ID(), Scope: ScopeDrive, AsOf: time.Now().UTC().Add(-time.Hour)})
	require.NoError(t, err)
	ptr := pointersOf(t, inst, "X")
	require.Len(t, ptr, 1)
	_, err = vfs.TrashDir(fs, a)
	require.NoError(t, err)
	_, err = Apply(b, &Item{Op: OpRemove, Instance: inst.Domain, ExternalID: "X", AsOf: time.Now().UTC()})
	require.NoError(t, err)
	_, err = fs.FileByID(ptr[0].ID())
	assert.NoError(t, err, "the drive pointer must survive a personal remove")
}
