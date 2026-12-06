package pointer

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ownedDrive makes an instance that owns the shared drive "Famille", with a
// member.
func ownedDrive(t *testing.T) (*instance.Instance, *Batch, *vfs.DirDoc) {
	t.Helper()
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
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
	return inst, b, team
}

func pointersOf(t *testing.T, inst *instance.Instance, externalID string) []*vfs.FileDoc {
	t.Helper()
	files, err := List(inst)
	require.NoError(t, err)
	var found []*vfs.FileDoc
	for _, f := range files {
		if f.Metadata[ExternalIDKey] == externalID {
			found = append(found, f)
		}
	}
	return found
}

// A person owns a shared drive holding the pointer of a document: the
// commands for her personal pointer, by externalId, must not hit it.
func TestDrivePointerIsNotHitByPersonalCommands(t *testing.T) {
	inst, b, team := ownedDrive(t)
	t0 := time.Now().UTC().Add(-time.Hour)
	// Bob created X in the drive: its pointer is on the owner's instance
	_, err := Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "X", Name: "X.docs-note", DirID: team.ID(), Scope: "drive", AsOf: t0})
	require.NoError(t, err)
	drivePtr, err := FindByExternalID(inst, "X")
	require.NoError(t, err)
	require.Equal(t, team.ID(), drivePtr.DirID)

	_, err = Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "X", Name: "X.docs-note", Role: "reader", AsOf: t0.Add(time.Minute)})
	require.NoError(t, err)
	inDocs := 0
	for _, f := range pointersOf(t, inst, "X") {
		if f.DirID != team.ID() {
			inDocs++
		}
	}
	assert.Equal(t, 1, inDocs, "a personal pointer is created next to the drive pointer")

	_, err = Apply(b, &Item{Op: OpRemove, Instance: inst.Domain, ExternalID: "X", AsOf: t0.Add(2 * time.Minute)})
	require.NoError(t, err)
	_, err = inst.VFS().FileByID(drivePtr.ID())
	assert.NoError(t, err, "the pointer of the shared drive must survive the removal of a personal pointer")
	assert.Len(t, pointersOf(t, inst, "X"), 1)

	_, err = Apply(b, &Item{Op: OpRemove, Instance: inst.Domain, ExternalID: "X", Scope: "drive", AsOf: t0.Add(3 * time.Minute)})
	require.NoError(t, err)
	assert.Empty(t, pointersOf(t, inst, "X"), "a command with the drive scope reaches the pointer of the drive")
}

func TestAnEnsureInAnOwnedDriveFindsItsPointerThereWhenReplayed(t *testing.T) {
	inst, b, _ := ownedDrive(t)
	t0 := time.Now().UTC().Add(-time.Hour)
	sub, err := vfs.Mkdir(inst.VFS(), "/Famille/Sub", nil)
	require.NoError(t, err)

	for i := 0; i < 2; i++ {
		_, err = Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "Z", Name: "Z.docs-note", DirID: sub.ID(), AsOf: t0.Add(time.Duration(i) * time.Minute)})
		require.NoError(t, err)
	}
	assert.Len(t, pointersOf(t, inst, "Z"), 1, "the replay of an ensure in the drive makes no second pointer")
	assert.Equal(t, sub.ID(), pointersOf(t, inst, "Z")[0].DirID)

	// A personal pointer of the same document is another file
	_, err = Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "Z", Name: "Z.docs-note", AsOf: t0.Add(time.Hour / 2)})
	require.NoError(t, err)
	assert.Len(t, pointersOf(t, inst, "Z"), 2)
}

func TestAnUnknownScopeIsDropped(t *testing.T) {
	_, err := Apply(&Batch{App: "a", Mime: "m", Folder: "f"}, &Item{Op: OpRemove, Instance: "x", ExternalID: "X", Scope: "everywhere", AsOf: time.Now()})
	assert.ErrorIs(t, err, errDefinitive)
}
