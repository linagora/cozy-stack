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

// The replica of a pointer shared alone, received by a sharing, has no
// document behind it for the instance that receives it: a sync must not take
// it for its own.
func TestASyncLeavesTheReplicaOfASharedFileAlone(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Docs"}
	t0 := time.Now().UTC().Add(-time.Hour)

	replica, err := Ensure(inst, b, &Item{ExternalID: "doc-replica", Name: "Replica.docs-note", AsOf: t0}, nil)
	require.NoError(t, err)
	s := &sharing.Sharing{SID: "classic-file", Active: true, Owner: false,
		Members: []sharing.Member{{Instance: "https://alice.example", Status: sharing.MemberStatusOwner}, {Instance: "https://" + inst.Domain, Status: sharing.MemberStatusReady}},
		Rules:   []sharing.Rule{{Title: "Replica", DocType: "io.cozy.files", Mime: b.Mime, Values: []string{replica.ID()}}}}
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, s))
	updated := replica.Clone().(*vfs.FileDoc)
	updated.AddReferencedBy(s.DocReference())
	require.NoError(t, inst.VFS().UpdateFileDoc(replica, updated))

	_, err = Apply(b, &Item{Op: OpSync, Instance: inst.Domain, Scope: ScopePersonal, AsOf: time.Now().UTC()})
	require.NoError(t, err)

	_, err = inst.VFS().FileByID(replica.ID())
	assert.NoError(t, err, "the replica of a pointer shared alone is not removed")
}
