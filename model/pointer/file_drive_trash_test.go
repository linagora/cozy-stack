package pointer

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/stretchr/testify/require"
)

// Trashing the root of a single-file drive revokes the drive: that is
// accepted. The commands after it break nothing: a drive restore finds no
// drive, a personal restore takes the file out of the trash as a personal one.
func TestTrashOfASingleFileDriveRoot(t *testing.T) {
	inst := pointerInstance(t)
	t0 := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", t0))))
	file := livePointer(t, inst, "doc")
	s := &sharing.Sharing{Drive: true, Owner: true, Active: true, Description: "Plan",
		Members: []sharing.Member{{Status: sharing.MemberStatusOwner, Instance: inst.PageURL("", nil), Email: "alice@example.com"}},
		Rules:   []sharing.Rule{{Title: "Plan", DocType: consts.Files, Values: []string{file.ID()}}}}
	_, err := s.Create(inst)
	require.NoError(t, err)
	stored, err := inst.VFS().FileByID(file.ID())
	require.NoError(t, err)
	require.Contains(t, stored.ReferencedBy, couchdb.DocReference{Type: consts.Sharings, ID: s.SID}, "a normal creation references the root")

	drive := func(op Operation, at time.Time) error {
		return deliver(batchOf(commandOf(inst, op, "doc", at, `,"scope":"drive"`)))
	}
	require.NoError(t, drive(OpTrash, time.Now().UTC()))
	trashed, err := inst.VFS().FileByID(file.ID())
	require.NoError(t, err)
	require.True(t, trashed.Trashed)
	var revoked sharing.Sharing
	err = couchdb.GetDoc(inst, consts.Sharings, s.SID, &revoked)
	if err != nil {
		require.True(t, couchdb.IsNotFoundError(err), "the revoked drive is deleted: %s", err)
	} else {
		require.False(t, revoked.Active, "the trash revokes the drive")
	}

	require.NoError(t, drive(OpRestore, time.Now().Add(time.Second).UTC()), "a drive restore finds no drive")
	still, err := inst.VFS().FileByID(file.ID())
	require.NoError(t, err)
	require.True(t, still.Trashed, "and changes nothing")
	require.NoError(t, deliver(batchOf(commandOf(inst, OpRestore, "doc", time.Now().Add(2*time.Second).UTC(), ""))))
	restored, err := inst.VFS().FileByID(file.ID())
	require.NoError(t, err)
	require.False(t, restored.Trashed, "the personal restore takes it out of the trash")
}
