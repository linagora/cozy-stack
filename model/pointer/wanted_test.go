package pointer

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTheExternalIdOfAWantedPointerIsTrimmed(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Docs"}
	t0 := time.Now().UTC().Add(-time.Hour)
	file, err := Ensure(inst, b, &Item{ExternalID: "X", Name: "X.docs-note", AsOf: t0}, nil)
	require.NoError(t, err)

	_, err = Apply(b, &Item{Op: OpSync, Instance: inst.Domain, Scope: ScopePersonal, AsOf: time.Now().UTC(),
		Wanted: []Wanted{{ExternalID: " X ", Name: "X.docs-note"}}})
	require.NoError(t, err)

	_, err = inst.VFS().FileByID(file.ID())
	assert.NoError(t, err, "the pointer wanted with spaces around its id is kept")
	assert.Len(t, pointersOf(t, inst, "X"), 1)
	assert.Empty(t, pointersOf(t, inst, " X "))
}
