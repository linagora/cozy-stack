package pointer

import (
	"os"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTheNameIsMadeUniqueInTheFolderTheFileEndsIn(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Docs"}
	t0 := time.Now().UTC().Add(-time.Hour)
	fs := inst.VFS()

	dest, err := vfs.MkdirAll(fs, "/Dest")
	require.NoError(t, err)
	_, err = vfs.MkdirAll(fs, "/Dest/Memo.docs-note")
	require.NoError(t, err)
	_, err = Ensure(inst, b, &Item{ExternalID: "taken", Name: "Plan.docs-note", DirID: dest.ID(), AsOf: t0}, nil)
	require.NoError(t, err)
	_, err = Ensure(inst, b, &Item{ExternalID: "plan", Name: "Plan.docs-note", AsOf: t0}, nil)
	require.NoError(t, err)
	_, err = Ensure(inst, b, &Item{ExternalID: "memo", Name: "Memo.docs-note", AsOf: t0}, nil)
	require.NoError(t, err)

	for _, id := range []string{"plan", "memo"} {
		name := map[string]string{"plan": "Plan.docs-note", "memo": "Memo.docs-note"}[id]
		_, err = Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: id, Name: name, DirID: dest.ID(), AsOf: t0.Add(time.Minute)})
		require.NoError(t, err, "a name taken in the folder of arrival is suffixed, not a poison message")
	}
	plan, err := FindByExternalID(inst, "plan")
	require.NoError(t, err)
	assert.Equal(t, dest.ID(), plan.DirID)
	assert.Equal(t, "Plan (2).docs-note", plan.DocName)
	memo, err := FindByExternalID(inst, "memo")
	require.NoError(t, err)
	assert.Equal(t, "Memo (2).docs-note", memo.DocName, "a folder of the same name counts")
}

func TestAnExistingNameIsDefinitive(t *testing.T) {
	assert.ErrorIs(t, permanentOrNot(os.ErrExist), errDefinitive)
}
