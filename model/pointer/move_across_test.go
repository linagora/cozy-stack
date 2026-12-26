package pointer

import (
	"fmt"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

// A pointer moved from a drive of one instance to the personal space of
// another: the event, published by the instance it arrived on, names the
// instance and the drive it left, read on that instance.
func TestAMoveFromAnotherInstanceTellsTheDriveLeft(t *testing.T) {
	owner := pointerInstance(t)
	s, root := ownedDrive(t, owner)
	member := testutils.NewSetup(t, t.Name()+"member").GetTestInstance()
	plans, err := vfs.Mkdir(member.VFS(), "/Plans", nil)
	require.NoError(t, err)
	identity := &vfs.Pointer{ExternalID: "doc", Role: "editor"}
	before := capture.Item{ID: "old-id", Type: consts.FileType, Name: "Plan.docs-note", DirID: root.ID(), Mime: docsMime,
		Pointer: identity, Instance: owner.Domain}
	after := capture.Item{ID: "new-id", Type: consts.FileType, Name: "Plan.docs-note", DirID: plans.ID(), Mime: docsMime, Pointer: identity}
	e := capture.Event{Action: capture.Moved, Item: after, Before: &before, Time: time.Now(),
		Origin: capture.Origin{Actor: capture.Actor{Domain: member.Domain, Owner: true}}}
	require.True(t, wantsEvent(e))

	msg := moveMessage(t, member, e)
	require.NotNil(t, msg)
	require.Equal(t, member.Domain, msg.Data.Instance)
	require.Equal(t, owner.Domain, msg.Data.From.Instance)
	require.Equal(t, "old-id", msg.Data.From.ID)
	require.Equal(t, root.ID(), msg.Data.From.DirID)
	require.Equal(t, s.SID, msg.Data.From.DriveID)
	require.Empty(t, msg.Data.DriveID)

	// From a folder the instance left has no longer: nothing can be told.
	before.DirID = "missing-dir"
	require.Nil(t, moveMessage(t, member, e))
}

func moveBackAcrossOf(inst string, doc, name, dirID string, asOf time.Time) string {
	return fmt.Sprintf(`{"op":"ensure","instance":%q,"externalId":%q,"name":%q,"role":"editor","dirId":%q,"asOf":%q}`,
		inst, doc, name, dirID, asOf.Format(time.RFC3339Nano))
}

// When the app refuses a move to another instance, its side service sends
// at 88c8e78 a remove of the file there and an ensure with the folder it
// left on the first instance, without a fileId or a proof. The stack writes
// the pointer back only in the folder it kept for that document.
func TestAMoveToAnotherInstanceRefusedByTheAppPutsThePointerBack(t *testing.T) {
	inst := pointerInstance(t)
	_, root := ownedDrive(t, inst)
	left := pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc")
	other, err := vfs.Mkdir(inst.VFS(), "/Other", nil)
	require.NoError(t, err)
	t0 := time.Now().Add(time.Second).UTC()

	// No folder kept for the document: refused.
	require.ErrorIs(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", root.ID(), t0))), rabbitmq.ErrMalformed)

	require.NoError(t, RecordMovedOut(inst, left))
	require.NoError(t, inst.VFS().DestroyFile(left))
	require.ErrorIs(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", other.ID(), t0))), rabbitmq.ErrMalformed, "another folder")
	require.ErrorIs(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "other-doc", "Plan.docs-note", root.ID(), t0))), rabbitmq.ErrMalformed, "another document")

	require.NoError(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", root.ID(), t0))))
	back := livePointer(t, inst, "doc")
	require.Equal(t, root.ID(), back.DirID)
	require.Equal(t, "Plan.docs-note", back.DocName)

	// A redelivery writes no second pointer.
	require.NoError(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", root.ID(), t0.Add(time.Second)))))
	require.Equal(t, back.ID(), livePointer(t, inst, "doc").ID())
}
