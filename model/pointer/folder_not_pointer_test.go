package pointer

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Review repro 3: a folder carrying an externalId (written by a client through
// the folder routes) must never be taken for a pointer.
func TestReviewAFolderIsNoPointer(t *testing.T) {
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Docs"}
	dir, err := vfs.Mkdir(inst.VFS(), "/Contrats", nil)
	require.NoError(t, err)
	child, err := vfs.Mkdir(inst.VFS(), "/Contrats/2026", nil)
	require.NoError(t, err)
	patched := dir.Clone().(*vfs.DirDoc)
	patched.Metadata = vfs.Metadata{"externalId": "X"}
	require.NoError(t, inst.VFS().UpdateDirDoc(dir, patched))
	out, err := Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "X", Name: "X.docs-note", Role: "reader", AsOf: time.Now().UTC()})
	t.Logf("ensure: %s %v", out, err)
	out, err = Apply(b, &Item{Op: OpRemove, Instance: inst.Domain, ExternalID: "X", AsOf: time.Now().UTC()})
	t.Logf("remove: %s %v", out, err)
	got, err := inst.VFS().DirByID(dir.ID())
	assert.NoError(t, err, "the folder must still be a folder")
	if got != nil {
		assert.Equal(t, "/Contrats", got.Fullpath)
	}
	_, err = inst.VFS().DirByID(child.ID())
	assert.NoError(t, err, "its child must stay")
}
