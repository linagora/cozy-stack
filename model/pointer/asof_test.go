package pointer

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A remove read before a sync, and redelivered after it, must find the asOf
// of the sync on a pointer the sync left unchanged.
func TestASyncMovesTheAsOfOfAnUnchangedPointerForward(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Docs"}
	t0 := time.Now().UTC().Add(-3 * time.Hour)
	t1, t2 := t0.Add(time.Hour), t0.Add(2*time.Hour)

	file, err := Ensure(inst, b, &Item{ExternalID: "X", Name: "X.docs-note", Role: "owner", AsOf: t0}, nil)
	require.NoError(t, err)
	_, err = Apply(b, &Item{Op: OpSync, Instance: inst.Domain, Scope: ScopePersonal, AsOf: t2,
		Wanted: []Wanted{{ExternalID: "X", Name: "X.docs-note", Role: "owner"}}})
	require.NoError(t, err)

	outcome, err := Apply(b, &Item{Op: OpRemove, Instance: inst.Domain, ExternalID: "X", AsOf: t1})
	require.NoError(t, err)
	assert.Equal(t, Stale, outcome)
	_, err = inst.VFS().FileByID(file.ID())
	assert.NoError(t, err, "a remove read before the sync does not undo it")
}
