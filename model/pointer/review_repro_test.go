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

// Review repro: a person (B2C) owns a shared drive holding the pointer of a
// document. Commands addressed to her personal pointer by externalId hit the
// drive pointer instead.
func TestReviewDrivePointerHitByPersonalCommands(t *testing.T) {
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
	t0 := time.Now().UTC().Add(-time.Hour)
	// Bob created X in the drive: its pointer is on the owner's instance
	_, err = Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "X", Name: "X.docs-note", DirID: team.ID(), AsOf: t0})
	require.NoError(t, err)
	drivePtr, err := FindByExternalID(inst, "X")
	require.NoError(t, err)
	require.Equal(t, team.ID(), drivePtr.DirID)

	// Bob shares X with her directly: reconcile within X sends an ensure of her personal pointer
	_, err = Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "X", Name: "X.docs-note", Role: "reader", AsOf: t0.Add(time.Minute)})
	require.NoError(t, err)
	files, err := List(inst)
	require.NoError(t, err)
	inDocs := 0
	for _, f := range files {
		if f.DirID != team.ID() {
			inDocs++
		}
	}
	assert.Equal(t, 1, inDocs, "a personal pointer should be created next to the drive pointer")

	// Bob removes her access: reconcile within X sends remove X (others)
	_, err = Apply(b, &Item{Op: OpRemove, Instance: inst.Domain, ExternalID: "X", AsOf: t0.Add(2 * time.Minute)})
	require.NoError(t, err)
	_, err = inst.VFS().FileByID(drivePtr.ID())
	assert.NoError(t, err, "the pointer of the shared drive must survive the removal of a personal pointer")
}
