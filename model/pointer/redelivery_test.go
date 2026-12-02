package pointer

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A remove that names its file by fileId, redelivered after the file is gone
// (its batch was rejected for another item), leaves the other pointers of the
// same document alone (review of the fuzz lot, 30/11)
func TestARedeliveredRemoveByFileIdLeavesTheOtherPointer(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	inst, b, _ := ownedDrive(t)
	t0 := time.Now().UTC().Add(-time.Hour)
	_, err := Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "X", Name: "X.docs-note", AsOf: t0})
	require.NoError(t, err)
	mine := pointersOf(t, inst, "X")
	require.Len(t, mine, 1)
	// A second file of the same document, arrived by a refused move, then removed by its fileId
	box, err := vfs.MkdirAll(inst.VFS(), "/Arrivee")
	require.NoError(t, err)
	arrived, err := Ensure(inst, b, &Item{ExternalID: "X", Name: "X.docs-note", DirID: box.ID(), AsOf: t0}, nil)
	require.NoError(t, err)
	remove := Item{Op: OpRemove, Instance: inst.Domain, ExternalID: "X", FileID: arrived.ID(), AsOf: time.Now().UTC()}
	first, again := remove, remove
	_, err = Apply(b, &first)
	require.NoError(t, err)
	_, err = Apply(b, &again)
	require.NoError(t, err)
	_, err = inst.VFS().FileByID(mine[0].ID())
	assert.NoError(t, err, "the personal pointer survives the redelivery of the remove of another file")
}
