package pointer

import (
	"fmt"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestASyncOfUnchangedPointersWritesNone(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Docs"}
	t0 := time.Now().UTC().Add(-3 * time.Hour)

	revs := map[string]string{}
	var wanted []Wanted
	for i := 0; i < 50; i++ {
		id := fmt.Sprintf("doc-%d", i)
		f, err := Ensure(inst, b, &Item{ExternalID: id, Name: id + ".docs-note", Role: "owner", AsOf: t0}, nil)
		require.NoError(t, err)
		revs[f.ID()] = f.Rev()
		wanted = append(wanted, Wanted{ExternalID: id, Name: id + ".docs-note", Role: "owner"})
	}
	start := time.Now()
	_, err := Apply(b, &Item{Op: OpSync, Instance: inst.Domain, Scope: ScopePersonal, AsOf: t0.Add(time.Hour), Wanted: wanted})
	require.NoError(t, err)
	t.Logf("sync of 50 unchanged pointers: %s", time.Since(start))

	written := 0
	for id, rev := range revs {
		f, err := inst.VFS().FileByID(id)
		require.NoError(t, err)
		if f.Rev() != rev {
			written++
		}
	}
	assert.Zero(t, written, "pointers written by the sync")
}

func TestTheMarkOfASyncMakesTheOlderCommandsStale(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	inst, b, team := ownedDrive(t)
	t0 := time.Now().UTC().Add(-3 * time.Hour)
	t1 := t0.Add(time.Hour)

	_, err := Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "X", Name: "X.docs-note", AsOf: t0})
	require.NoError(t, err)
	// The sync guards what was made after its read: it is read after the pointer
	time.Sleep(10 * time.Millisecond)
	t2 := time.Now().UTC()
	t3 := t2.Add(2 * time.Minute)
	// The sync, read at t2, wants nothing: X goes, and leaves no trace
	outcome, err := Apply(b, &Item{Op: OpSync, Instance: inst.Domain, Scope: ScopePersonal, AsOf: t2})
	require.NoError(t, err)
	assert.Equal(t, Done, outcome)
	assert.Empty(t, pointersOf(t, inst, "X"))

	t.Run("AnOlderEnsureDoesNotMakeARemovedPointerAgain", func(t *testing.T) {
		outcome, err := Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "X", Name: "X.docs-note", AsOf: t1})
		require.NoError(t, err)
		assert.Equal(t, Stale, outcome)
		assert.Empty(t, pointersOf(t, inst, "X"))
	})

	t.Run("ALaterCommandIsApplied", func(t *testing.T) {
		outcome, err := Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "X", Name: "X.docs-note", AsOf: t3})
		require.NoError(t, err)
		assert.Equal(t, Done, outcome)
		assert.Len(t, pointersOf(t, inst, "X"), 1)
	})

	t.Run("ACommandOnADrivePointerKeepsOnlyItsOwnGuard", func(t *testing.T) {
		outcome, err := Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "D", Name: "D.docs-note", DirID: team.ID(), Scope: ScopeDrive, AsOf: t1})
		require.NoError(t, err)
		assert.Equal(t, Done, outcome)
		assert.Len(t, pointersOf(t, inst, "D"), 1)
	})

	t.Run("AnOlderSyncIsStale", func(t *testing.T) {
		outcome, err := Apply(b, &Item{Op: OpSync, Instance: inst.Domain, Scope: ScopePersonal, AsOf: t1})
		require.NoError(t, err)
		assert.Equal(t, Stale, outcome)
		assert.Len(t, pointersOf(t, inst, "X"), 1, "an older sync does not remove what a later command made")
		mark, err := readSyncMark(inst, b.Mime)
		require.NoError(t, err)
		assert.True(t, mark.Equal(t2), "the mark does not go back: %s", mark)
	})
}
