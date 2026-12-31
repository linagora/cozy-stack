package pointer

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/stretchr/testify/require"
)

// The restore of one file the side service sends when the app refuses its
// trash, at 88c8e78 (drive-events.ts, fileTrashed), dated when it sends it:
// the pointer comes back where it was trashed from.
func TestTheRestoreOfOneFile(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	plans, err := vfs.Mkdir(fs, "/Plans", nil)
	require.NoError(t, err)
	pointer := pointerFile(t, inst, plans.ID(), "Plan.docs-note", "doc")
	trashedAt := pointer.CozyMetadata.UpdatedAt
	_, err = vfs.TrashFile(fs, pointer)
	require.NoError(t, err)
	restore := func(doc, id string, asOf time.Time) error {
		return deliver(batchOf(fileGestureOf(inst, OpRestore, doc, id, asOf)))
	}

	// Older than the trash: the person trashed it again since.
	require.NoError(t, restore("doc", pointer.ID(), trashedAt.Add(-time.Minute)))
	require.True(t, storedFile(t, inst, pointer.ID()).Trashed)

	require.NoError(t, restore("doc", pointer.ID(), time.Now().Add(time.Second)))
	restored := storedFile(t, inst, pointer.ID())
	require.False(t, restored.Trashed)
	require.Equal(t, plans.ID(), restored.DirID)
	require.Equal(t, "Plan.docs-note", restored.DocName)

	// Live, or of another document: nothing, or refused.
	require.NoError(t, restore("doc", pointer.ID(), time.Now().Add(2*time.Second)))
	require.NoError(t, restore("doc", "no-such-file", time.Now().Add(2*time.Second)))
	_, err = vfs.TrashFile(fs, restored)
	require.NoError(t, err)
	require.ErrorIs(t, restore("other", pointer.ID(), time.Now().Add(3*time.Second)), rabbitmq.ErrMalformed)
	require.True(t, storedFile(t, inst, pointer.ID()).Trashed)

	// In a drive: back in the drive.
	_, root := ownedDrive(t, inst)
	inDrive := pointerFile(t, inst, root.ID(), "Team.docs-note", "team-doc")
	_, err = vfs.TrashFile(fs, inDrive)
	require.NoError(t, err)
	require.NoError(t, restore("team-doc", inDrive.ID(), time.Now().Add(time.Second)))
	back := storedFile(t, inst, inDrive.ID())
	require.False(t, back.Trashed)
	require.Equal(t, root.ID(), back.DirID)
}

// A restore older than the last command applied to the pointer, than its
// trash, or than the last sync of a personal pointer, changes nothing: each
// date is checked alone.
func TestTheRestoreOfOneFileIsDated(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	plans, err := vfs.Mkdir(fs, "/Plans", nil)
	require.NoError(t, err)
	// After the trash the person did now: a restore older than a gesture of
	// the person changes nothing anyway.
	at := time.Now().UTC().Add(3 * time.Minute)
	for _, tc := range []struct {
		name           string
		asOf, trashed  time.Time
		pointerApplied time.Time
		restored       bool
		// The sync mark of the instance stays: this case comes last.
		syncedAt time.Time
	}{
		{"older than the last command", at.Add(-time.Minute), at.Add(-2 * time.Minute), at, false, time.Time{}},
		{"older than the trash", at.Add(-time.Minute), at, at.Add(-2 * time.Minute), false, time.Time{}},
		{"newer than both", at.Add(-time.Minute), at.Add(-2 * time.Minute), at.Add(-2 * time.Minute), true, time.Time{}},
		{"older than the last sync", at.Add(-time.Minute), at.Add(-2 * time.Minute), at.Add(-2 * time.Minute), false, at},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !tc.syncedAt.IsZero() {
				require.NoError(t, writeSyncMark(inst, docsMime, tc.syncedAt))
			}
			doc := "doc-" + tc.name
			pointer := pointerFile(t, inst, plans.ID(), doc+".docs-note", doc)
			trashed, err := vfs.TrashFile(fs, pointer)
			require.NoError(t, err)
			trashed.Pointer.AsOf = tc.pointerApplied
			trashed.CozyMetadata.TrashedAt = &tc.trashed
			require.NoError(t, couchdb.UpdateDoc(inst, trashed))

			require.NoError(t, deliver(batchOf(fileGestureOf(inst, OpRestore, doc, pointer.ID(), tc.asOf))))
			require.Equal(t, !tc.restored, storedFile(t, inst, pointer.ID()).Trashed)
		})
	}
}
