package pointer

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

func TestLookupRespectsRequestedScopeAndMime(t *testing.T) {
	if testing.Short() {
		t.Skip("requires an instance")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	b := &Batch{App: "docs", Mime: "application/vnd.twake.docs", Folder: "Docs"}
	it := &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "one", Name: "Plan.docs-note", AsOf: time.Now().UTC()}
	source, err := Ensure(inst, b, it, nil)
	require.NoError(t, err)
	at, err := it.lookupPlace(inst)
	require.NoError(t, err)
	got, err := find(inst, b.Mime, "", it.ExternalID, at)
	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, source.ID(), got.ID())
	it.Scope = ScopeDrive
	at, err = it.lookupPlace(inst)
	require.NoError(t, err)
	got, err = find(inst, b.Mime, "", it.ExternalID, at)
	require.NoError(t, err)
	require.Nil(t, got)
	got, err = find(inst, "text/plain", "", it.ExternalID, placePersonal)
	require.NoError(t, err)
	require.Nil(t, got)
}
