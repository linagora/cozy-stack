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

func TestSyncLeavesAnOrphanAlone(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Docs"}
	team, err := vfs.MkdirAll(inst.VFS(), "/Team")
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, &sharing.Sharing{
		SID: "drive-team", Drive: true, Active: true, Owner: true,
		Members: []sharing.Member{{Instance: "https://" + inst.Domain, Status: sharing.MemberStatusOwner}},
		Rules:   []sharing.Rule{{Title: "Team", DocType: consts.Files, Values: []string{team.ID()}}},
	}))
	t0 := time.Now().UTC().Add(-time.Hour)
	lost, err := vfs.MkdirAll(inst.VFS(), "/Lost")
	require.NoError(t, err)
	orphan, err := Ensure(inst, b, &Item{ExternalID: "doc-orphan", Name: "Orphan.docs-note", DirID: lost.ID(), AsOf: t0}, nil)
	require.NoError(t, err)
	require.NoError(t, inst.VFS().DeleteDirDoc(lost))

	sync := Item{Op: OpSync, Instance: inst.Domain, Scope: ScopePersonal, AsOf: time.Now().UTC()}
	_, err = Apply(b, &sync)
	assert.NoError(t, err, "a pointer whose folder is gone does not stop the sync")
	_, err = inst.VFS().FileByID(orphan.ID())
	assert.NoError(t, err, "its place is unknown: it is left alone")
}

func TestOrphanWithoutAnySharingIsNotCleanedUp(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Docs"}
	t0 := time.Now().UTC().Add(-time.Hour)
	lost, err := vfs.MkdirAll(inst.VFS(), "/Lost")
	require.NoError(t, err)
	orphan, err := Ensure(inst, b, &Item{ExternalID: "doc-orphan", Name: "Orphan.docs-note", DirID: lost.ID(), AsOf: t0}, nil)
	require.NoError(t, err)
	require.NoError(t, inst.VFS().DeleteDirDoc(lost))

	sync := Item{Op: OpSync, Instance: inst.Domain, Scope: ScopePersonal, AsOf: time.Now().UTC()}
	_, err = Apply(b, &sync)
	assert.NoError(t, err, "a pointer whose folder is gone does not stop the sync")
	_, err = inst.VFS().FileByID(orphan.ID())
	assert.NoError(t, err, "its place is unknown: it is left alone")
}
