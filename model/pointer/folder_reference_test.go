package pointer

import (
	"testing"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/stretchr/testify/require"
)

// A folder bound before the stack gave it the reference of the app gets it,
// and stays the folder of the pointers.
func TestTheBoundFolderGetsTheReferenceOfTheApp(t *testing.T) {
	inst := pointerInstance(t)
	dir, err := EnsureFolder(inst, "docsng")
	require.NoError(t, err)
	require.Contains(t, dir.ReferencedBy, appReference("docsng"))
	without := dir.Clone().(*vfs.DirDoc)
	without.ReferencedBy = []couchdb.DocReference{}
	require.NoError(t, inst.VFS().UpdateDirDoc(dir, without))

	again, err := EnsureFolder(inst, "docsng")
	require.NoError(t, err)
	require.Equal(t, dir.ID(), again.ID())
	require.Contains(t, again.ReferencedBy, appReference("docsng"))
}

// shareTheReferenceOfTheApp makes an active sharing whose rule matches the
// folders that carry the reference of the app.
func shareTheReferenceOfTheApp(t *testing.T, inst *instance.Instance) {
	t.Helper()
	ref := appReference("docsng")
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Description: "Apps",
		Rules: []sharing.Rule{{Title: "Apps", DocType: consts.Files, Selector: couchdb.SelectorReferencedBy,
			Values: []string{ref.Type + "/" + ref.ID}}}}))
}

// R13 of linagora/cozy-stack#5747: the reference is checked before it is
// saved. A bound folder that the reference would expose does not get it, and
// stays bound.
func TestABoundFolderTheReferenceWouldExposeDoesNotGetIt(t *testing.T) {
	inst := pointerInstance(t)
	dir, err := EnsureFolder(inst, "docsng")
	require.NoError(t, err)
	without := dir.Clone().(*vfs.DirDoc)
	without.ReferencedBy = []couchdb.DocReference{}
	require.NoError(t, inst.VFS().UpdateDirDoc(dir, without))
	shareTheReferenceOfTheApp(t, inst)

	again, err := EnsureFolder(inst, "docsng")
	require.NoError(t, err)
	require.Equal(t, dir.ID(), again.ID(), "still the bound folder")
	stored, err := inst.VFS().DirByID(dir.ID())
	require.NoError(t, err)
	require.NotContains(t, stored.ReferencedBy, appReference("docsng"), "no reference saved")
}

// R13: a new folder that its reference would expose is not made.
func TestANewFolderTheReferenceWouldExposeIsNotMade(t *testing.T) {
	inst := pointerInstance(t)
	shareTheReferenceOfTheApp(t, inst)

	_, err := EnsureFolder(inst, "docsng")
	require.ErrorIs(t, err, errUnsafeFolder)
	_, err = inst.VFS().DirByPath("/Docs")
	require.Error(t, err, "no folder made")
}
