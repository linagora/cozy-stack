package pointer

import (
	"errors"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// CouchDB ignores these characters when it compares a path: the folder checked
// would not be the folder found
func TestAFolderWithAnInvisibleCharacterIsRefused(t *testing.T) {
	asOf := time.Now().UTC().Add(-time.Minute)
	for _, folder := range []string{"\u200b", "\u00ad", string(rune(0xFEFF)), ".\u200bcozy_trash", "\u200b..", "Docs\u200b", "\u202eDocs", "Docs\tx", "Docs\x7f", "\xff"} {
		assert.Error(t, checkedEnsure(folder, asOf, nil), "folder %+q", folder)
		assert.Error(t, checkedEnsure("Docs", asOf, &Fallback{Instance: "alice.example.net", Folder: folder}), "fallback folder %+q", folder)
	}
	for _, folder := range []string{"Café", "Café", "Mes documents", "文書"} {
		assert.NoError(t, checkedEnsure(folder, asOf, nil), "folder %+q", folder)
	}
}

func TestAnIllegalMimeIsDefinitive(t *testing.T) {
	assert.ErrorIs(t, permanentOrNot(vfs.ErrIllegalMime), errDefinitive)
}

func TestABatchWithoutFolderWritesNothingAtTheRoot(t *testing.T) {
	inst, _, _ := ownedDrive(t)
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs"}
	_, err := Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "gap", Name: "Gap.docs-note", AsOf: time.Now().UTC(), DirID: "gone"})
	assert.True(t, errors.Is(err, errDefinitive), "%v", err)
	f, err := FindByExternalID(inst, "gap")
	require.NoError(t, err)
	assert.Nil(t, f)
}

// The folder of a drive, as the Drive of a member shows it: without a folder in
// the batch, the pointer still goes to the drive the member writes in.
func TestABatchWithoutFolderIsStillRedirectedToTheDrive(t *testing.T) {
	owner, _, team := ownedDrive(t)
	member := testutils.NewSetup(t, t.Name()+"_member").GetTestInstance()
	s, err := sharing.FindSharing(owner, "drive-famille")
	require.NoError(t, err)
	s.Members[1].Instance = "https://" + member.Domain
	require.NoError(t, couchdb.UpdateDoc(owner, s))
	require.NoError(t, couchdb.CreateNamedDocWithDB(member, &sharing.Sharing{
		SID: s.SID, Drive: true, Active: true, Members: s.Members, Rules: s.Rules,
	}))

	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs"}
	_, err = Apply(b, &Item{Op: OpEnsure, Instance: member.Domain, ExternalID: "redirected", Name: "R.docs-note", AsOf: time.Now().UTC(), DirID: team.ID()})
	require.NoError(t, err)
	assert.Len(t, pointersOf(t, owner, "redirected"), 1)
}

func TestAWantedNameIsTrimmedAsTheNameOfAnItem(t *testing.T) {
	inst, _, _ := ownedDrive(t)
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Docs"}
	sync := func() string {
		_, err := Apply(b, &Item{Op: OpSync, Instance: inst.Domain, Scope: ScopePersonal, AsOf: time.Now().UTC(), Wanted: []Wanted{{ExternalID: "padded", Name: " Padded.docs-note "}}})
		require.NoError(t, err)
		f, err := FindByExternalID(inst, "padded")
		require.NoError(t, err)
		require.NotNil(t, f)
		assert.Equal(t, "Padded.docs-note", f.DocName)
		return f.Rev()
	}
	first := sync()
	assert.Equal(t, first, sync(), "the same sync writes nothing")
}
