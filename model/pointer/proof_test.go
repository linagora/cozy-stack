package pointer

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// proofs records the proof told by each change of a file
func proofs(t *testing.T) *[]string {
	t.Helper()
	var got []string
	prev := vfs.FileChanged
	vfs.FileChanged = func(db prefixer.Prefixer, olddoc, newdoc *vfs.FileDoc) {
		if newdoc != nil {
			got = append(got, newdoc.CreationProof())
		}
		prev(db, olddoc, newdoc)
	}
	t.Cleanup(func() { vfs.FileChanged = prev })
	return &got
}

func TestTheProofOfACreationIsToldByThatCreationOnly(t *testing.T) {
	inst, b, team := ownedDrive(t)
	got := proofs(t)
	ensure := func(name string) {
		t.Helper()
		_, err := Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "proof", Name: name, AsOf: time.Now().UTC(), DirID: team.ID(), Proof: "one"})
		require.NoError(t, err)
	}
	ensure("A.docs-note")
	assert.Equal(t, []string{"one"}, *got)

	// Delivered again, it updates: no proof
	ensure("B.docs-note")
	assert.NotContains(t, (*got)[1:], "one")

	f, err := inst.VFS().FileByID(pointersOf(t, inst, "proof")[0].ID())
	require.NoError(t, err)
	assert.Empty(t, f.CreationProof())
	raw, err := json.Marshal(f)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), `"one"`)

	// Neither does a copy, nor a rename, of a doc that has one in memory
	f.MarkCreationProof("one")
	cp, err := vfs.CreateFileDocCopy(f, "", "Copy.docs-note")
	require.NoError(t, err)
	assert.Empty(t, cp.CreationProof())
	assert.Empty(t, f.Clone().(*vfs.FileDoc).CreationProof())
	name := "C.docs-note"
	renamed, err := vfs.ModifyFileMetadata(inst.VFS(), f, &vfs.DocPatch{Name: &name})
	require.NoError(t, err)
	assert.Empty(t, renamed.CreationProof())
}

func TestTheProofIsLostOutOfTheFolderAsked(t *testing.T) {
	inst, b, team := ownedDrive(t)
	got := proofs(t)
	items := map[string]*Item{
		"the folder is gone":     {DirID: "gone"},
		"the member is refused":  {DirID: team.ID(), Member: "https://nobody.example", Fallback: &Fallback{Instance: inst.Domain, Folder: "Docs"}},
		"gone, with a fallback":  {DirID: "gone", Fallback: &Fallback{Instance: inst.Domain, Folder: "Docs"}},
		"no folder in the item":  {},
		"gone, for a new member": {DirID: "gone", Member: "https://bob.example"},
	}
	for label, it := range items {
		*got = nil
		it.Op, it.Instance, it.ExternalID, it.Name, it.AsOf, it.Proof = OpEnsure, inst.Domain, label, label+".docs-note", time.Now().UTC(), "one"
		_, err := Apply(b, it)
		require.NoError(t, err, label)
		require.NotEmpty(t, *got, label)
		assert.NotContains(t, *got, "one", label)
	}

	*got = nil
	_, err := Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "member", Name: "Member.docs-note", AsOf: time.Now().UTC(), DirID: team.ID(), Member: "https://bob.example", Proof: "one"})
	require.NoError(t, err)
	assert.Equal(t, []string{"one"}, *got, "the member writes in the drive")
}
