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

func TestAPointerRenamedByHandWithoutItsExtensionStaysAPointer(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Docs"}
	t0 := time.Now().UTC().Add(-time.Hour)

	file, err := Ensure(inst, b, &Item{ExternalID: "Y", Name: "Plan.docs-note", AsOf: t0}, nil)
	require.NoError(t, err)
	name := "Plan sans extension"
	_, err = vfs.ModifyFileMetadata(inst.VFS(), file, &vfs.DocPatch{Name: &name})
	require.NoError(t, err)
	renamed, err := inst.VFS().FileByID(file.ID())
	require.NoError(t, err)
	assert.Equal(t, b.Mime, renamed.Mime, "a pointer keeps its mime whatever its name")

	_, err = Ensure(inst, b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "Y", Name: "Plan sans extension.docs-note", AsOf: t0.Add(time.Minute)}, renamed)
	require.NoError(t, err)
	back, err := inst.VFS().FileByID(file.ID())
	require.NoError(t, err)
	assert.Equal(t, "Plan sans extension.docs-note", back.DocName, "the same file takes the name of the title back")
}
