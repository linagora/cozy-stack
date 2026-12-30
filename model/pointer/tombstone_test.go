package pointer

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// "application/x" with "y-z" and "application/x-y" with "z" are two
// tombstones, and the sync of one type drops none of the other.
func TestTombstonesOfTwoTypesStayApart(t *testing.T) {
	inst := pointerInstance(t)
	at := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, writeTombstone(inst, "application/x-y", "z", at))
	require.NoError(t, writeSyncMark(inst, "application/x", time.Now().UTC()))
	removed, err := removedAfter(inst, "application/x-y", "z", at.Add(-time.Minute))
	require.NoError(t, err)
	require.True(t, removed, "the tombstone of the other type stays")
	removed, err = removedAfter(inst, "application/x", "y-z", at.Add(-time.Minute))
	require.NoError(t, err)
	require.False(t, removed, "it is not one of this type")
}

// The cleanup goes through every tombstone of the type, page after page.
func TestTheSyncMarkDropsTombstonesPageAfterPage(t *testing.T) {
	inst := pointerInstance(t)
	tombstonePage = 3
	t.Cleanup(func() { tombstonePage = 1000 })
	at := time.Now().Add(-time.Hour).UTC()
	for i := range 7 {
		require.NoError(t, writeTombstone(inst, docsMime, fmt.Sprintf("doc-%d", i), at))
	}
	require.NoError(t, writeSyncMark(inst, docsMime, time.Now().UTC()))
	for i := range 7 {
		removed, err := removedAfter(inst, docsMime, fmt.Sprintf("doc-%d", i), at.Add(-time.Minute))
		require.NoError(t, err)
		require.False(t, removed, "doc-%d", i)
	}
}
