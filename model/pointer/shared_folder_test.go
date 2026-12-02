package pointer

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An ensure into the folder of a classic sharing, delivered twice, finds its
// pointer there the second time.
func TestAnEnsureInASharedFolderFindsItsPointerWhenReplayed(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Docs"}
	t0 := time.Now().UTC().Add(-time.Hour)

	shared, err := vfs.MkdirAll(inst.VFS(), "/Plans")
	require.NoError(t, err)
	s := &sharing.Sharing{SID: "classic-owned", Active: true, Owner: true,
		Members: []sharing.Member{{Instance: "https://" + inst.Domain, Status: sharing.MemberStatusOwner}, {Instance: "https://bob.example", Status: sharing.MemberStatusReady}},
		Rules:   []sharing.Rule{{Title: "Plans", DocType: "io.cozy.files", Values: []string{shared.ID()}}}}
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, s))
	olddir := shared.Clone().(*vfs.DirDoc)
	shared.AddReferencedBy(s.DocReference())
	require.NoError(t, inst.VFS().UpdateDirDoc(olddir, shared))

	for i := 0; i < 2; i++ {
		_, err = Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "X", Name: "X.docs-note", DirID: shared.ID(), AsOf: t0.Add(time.Duration(i) * time.Minute)})
		require.NoError(t, err)
	}
	assert.Len(t, pointersOf(t, inst, "X"), 1, "the replay of an ensure in a shared folder makes no second pointer")
}

// A classic sharing of a folder that holds pointers replicates them with the
// externalId and the dates of the source: the instance that receives them has
// no document behind them, and a sync must not take them for its own.
func TestASyncLeavesTheReplicasOfASharedFolderAlone(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Docs"}
	t0 := time.Now().UTC().Add(-time.Hour)

	received, err := vfs.MkdirAll(inst.VFS(), "/Shared with me/Plans")
	require.NoError(t, err)
	s := &sharing.Sharing{SID: "classic-plans", Active: true, Owner: false,
		Members: []sharing.Member{{Instance: "https://alice.example", Status: sharing.MemberStatusOwner}, {Instance: "https://" + inst.Domain, Status: sharing.MemberStatusReady}},
		Rules:   []sharing.Rule{{Title: "Plans", DocType: "io.cozy.files", Values: []string{received.ID()}}}}
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, s))
	olddir := received.Clone().(*vfs.DirDoc)
	received.AddReferencedBy(s.DocReference())
	require.NoError(t, inst.VFS().UpdateDirDoc(olddir, received))

	replica, err := Ensure(inst, b, &Item{ExternalID: "doc-replica", Name: "Replica.docs-note", DirID: received.ID(), AsOf: t0}, nil)
	require.NoError(t, err)
	own, err := Ensure(inst, b, &Item{ExternalID: "doc-own", Name: "Own.docs-note", AsOf: t0}, nil)
	require.NoError(t, err)

	_, err = Apply(b, &Item{Op: OpSync, Instance: inst.Domain, Scope: ScopePersonal, AsOf: time.Now().UTC()})
	require.NoError(t, err)

	_, err = inst.VFS().FileByID(replica.ID())
	assert.NoError(t, err, "the replica of a pointer received by a sharing is not removed")
	_, err = inst.VFS().FileByID(own.ID())
	assert.Error(t, err, "a personal pointer that is not wanted goes")

	_, err = Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "doc-replica", Name: "Replica.docs-note", AsOf: time.Now().UTC()})
	require.NoError(t, err)
	assert.Len(t, pointersOf(t, inst, "doc-replica"), 2, "an ensure makes the personal pointer next to the replica, and leaves the replica alone")
}
