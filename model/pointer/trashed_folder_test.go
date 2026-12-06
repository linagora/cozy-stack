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
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestZzMineADrivePointerInATrashedFolderSurvivesAPersonalRemove(t *testing.T) {
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Docs"}
	team, err := vfs.MkdirAll(inst.VFS(), "/Famille")
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, &sharing.Sharing{
		SID: "drive-famille", Drive: true, Active: true, Owner: true,
		Members: []sharing.Member{{Instance: "https://" + inst.Domain, Status: sharing.MemberStatusOwner}, {Instance: "https://bob.example", Status: sharing.MemberStatusReady}},
		Rules:   []sharing.Rule{{Title: "Famille", DocType: consts.Files, Values: []string{team.ID()}}},
	}))
	sub, err := vfs.MkdirAll(inst.VFS(), "/Famille/Vacances")
	require.NoError(t, err)
	t0 := time.Now().UTC().Add(-time.Hour)
	_, err = Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "X", Name: "X.docs-note", DirID: sub.ID(), Scope: ScopeDrive, AsOf: t0})
	require.NoError(t, err)
	files, err := List(inst)
	require.NoError(t, err)
	require.Len(t, files, 1)
	ptr := files[0]
	_, err = vfs.TrashDir(inst.VFS(), sub)
	require.NoError(t, err)
	out, err := Apply(b, &Item{Op: OpRemove, Instance: inst.Domain, ExternalID: "X", AsOf: time.Now().UTC()})
	t.Logf("remove: %s %v", out, err)
	_, err = inst.VFS().FileByID(ptr.ID())
	assert.NoError(t, err, "the pointer of the drive must survive a personal remove")
}

// On an instance that owns a drive, the personal pointer in a personal folder
// put in the trash is still personal.
func TestAPersonalPointerInATrashedFolderStaysPersonal(t *testing.T) {
	inst, b, _ := ownedDrive(t)
	t0 := time.Now().UTC().Add(-time.Hour)
	box, err := vfs.MkdirAll(inst.VFS(), "/Box")
	require.NoError(t, err)
	_, err = Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "Y", Name: "Y.docs-note", DirID: box.ID(), AsOf: t0})
	require.NoError(t, err)
	_, err = vfs.TrashDir(inst.VFS(), box)
	require.NoError(t, err)

	// The replay of an ensure finds it, and makes no second one
	_, err = Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "Y", Name: "Y.docs-note", AsOf: time.Now().UTC()})
	require.NoError(t, err)
	assert.Len(t, pointersOf(t, inst, "Y"), 1)
	// and a personal remove reaches it
	_, err = Apply(b, &Item{Op: OpRemove, Instance: inst.Domain, ExternalID: "Y", AsOf: time.Now().UTC().Add(time.Second)})
	require.NoError(t, err)
	assert.Empty(t, pointersOf(t, inst, "Y"))
}
