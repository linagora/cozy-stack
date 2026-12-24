package pointer

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/stretchr/testify/require"
)

// #5749 R3: when the removal of a second file sees a newer mark, the sync
// stops at once: the storage of the kept pointer is not completed after the
// stop.
func TestASyncOvertakenDuringTheRemovalOfASecondFileStopsAtOnce(t *testing.T) {
	inst := pointerInstance(t)
	half := halfCreated(t, inst, "aaaa-half", consts.RootDirID)
	half.CreatedAt = time.Now().Add(-time.Hour)
	require.NoError(t, couchdb.UpdateDoc(inst, half))
	pointerFile(t, inst, consts.RootDirID, "Plan (2).docs-note", "doc")
	asOf := time.Now().UTC()
	reads := 0
	readMarkOfSync = func(inst *instance.Instance, mime string) (time.Time, error) {
		reads++
		if reads > 1 {
			return asOf.Add(time.Minute), nil
		}
		return time.Time{}, nil
	}
	t.Cleanup(func() { readMarkOfSync = readSyncMark })

	b, err := ParseBatch(batchOf(syncOf(inst, asOf, Wanted{DocExternalID: "doc", Name: "Plan.docs-note", Role: "owner"})))
	require.NoError(t, err)
	require.NoError(t, b.Items[0].check(b))
	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	run := &batchRun{apps: map[string]string{}}
	require.NoError(t, run.applySync(inst, r, b, &b.Items[0], "docsng"))

	require.Equal(t, 2, reads, "the removal saw the newer mark")
	stored, err := inst.VFS().FileByID(half.ID())
	require.NoError(t, err)
	_, err = inst.VFS().OpenFile(stored)
	require.Error(t, err, "no storage is written after the stop")
}

// #5749 R3: a sync that finds a newer mark when it finishes leaves the
// tombstones to the newer sync.
func TestASyncThatFindsANewerMarkKeepsTheTombstones(t *testing.T) {
	inst := pointerInstance(t)
	t0 := time.Now().Add(-time.Hour).UTC()
	_, err := writeAsOf(inst, syncMarkID(docsMime), t0.Add(3*time.Minute))
	require.NoError(t, err)
	require.NoError(t, writeTombstone(inst, docsMime, "doc", t0.Add(time.Minute)))

	require.NoError(t, writeSyncMark(inst, docsMime, t0.Add(2*time.Minute)))
	removed, err := removedAfter(inst, docsMime, "doc", t0)
	require.NoError(t, err)
	require.True(t, removed, "the tombstone stays")
}
