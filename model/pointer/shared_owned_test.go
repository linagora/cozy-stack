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

// The pointers of the owner of a shared folder are its own: the personal
// commands find them there.
func TestThePointerOfTheOwnerInAFolderItSharesStaysPersonal(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Docs"}
	t0 := time.Now().UTC().Add(-time.Hour)

	projects, err := vfs.MkdirAll(inst.VFS(), "/Projets")
	require.NoError(t, err)
	s := &sharing.Sharing{SID: "classic-owner", Active: true, Owner: true,
		Members: []sharing.Member{{Instance: "https://" + inst.Domain, Status: sharing.MemberStatusOwner}, {Instance: "https://bob.example", Status: sharing.MemberStatusReady}},
		Rules:   []sharing.Rule{{Title: "Projets", DocType: "io.cozy.files", Values: []string{projects.ID()}}}}
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, s))
	olddir := projects.Clone().(*vfs.DirDoc)
	projects.AddReferencedBy(s.DocReference())
	require.NoError(t, inst.VFS().UpdateDirDoc(olddir, projects))

	// Alice filed X in the folder she shares
	_, err = Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "X", Name: "X.docs-note", DirID: projects.ID(), AsOf: t0})
	require.NoError(t, err)
	// The next event of Docs on X: her personal pointer is that one
	_, err = Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "X", Name: "X2.docs-note", Role: "owner", AsOf: time.Now().UTC()})
	require.NoError(t, err)

	found := pointersOf(t, inst, "X")
	require.Len(t, found, 1, "no second pointer in Docs")
	assert.Equal(t, projects.ID(), found[0].DirID)
	assert.Equal(t, "X2.docs-note", found[0].DocName)
}
