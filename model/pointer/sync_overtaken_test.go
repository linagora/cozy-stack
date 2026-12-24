package pointer

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// An overtaken sync updates no kept pointer either: it stops as a whole.
func TestAnOvertakenSyncUpdatesNothing(t *testing.T) {
	inst := pointerInstance(t)
	old := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", old))))
	require.NoError(t, writeSyncMark(inst, docsMime, time.Now().UTC()))
	b, err := ParseBatch(batchOf(syncOf(inst, old.Add(time.Minute), Wanted{DocExternalID: "doc", Name: "Renamed.docs-note", Role: "owner"})))
	require.NoError(t, err)
	require.NoError(t, b.Items[0].check(b))
	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	run := &batchRun{apps: map[string]string{}}
	require.NoError(t, run.applySync(inst, r, b, &b.Items[0], "docsng"))
	kept := livePointer(t, inst, "doc")
	require.Equal(t, "Plan.docs-note", kept.DocName, "not renamed")
	require.Equal(t, "editor", kept.Pointer.Role, "nor given a new role")
}
