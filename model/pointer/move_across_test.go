package pointer

import (
	"fmt"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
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

func TestAMoveAcrossInstancesIsToAnotherFolder(t *testing.T) {
	identity := &vfs.Pointer{ExternalID: "doc", Role: "editor"}
	old := &vfs.FileDoc{DirID: consts.RootDirID, Pointer: identity}
	file := &vfs.FileDoc{DirID: consts.RootDirID, Pointer: identity}
	require.False(t, MovedToAnotherFolder(old, file, false))
	require.True(t, MovedToAnotherFolder(old, file, true), "from one root to another")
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
	require.NoError(t, inst.VFS().DestroyFile(left))
	require.ErrorIs(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", root.ID(), t0))), rabbitmq.ErrMalformed)

	require.NoError(t, RecordMovedOut(inst, left))
	require.ErrorIs(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", other.ID(), t0))), rabbitmq.ErrMalformed, "another folder")
	require.ErrorIs(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "other-doc", "Plan.docs-note", root.ID(), t0))), rabbitmq.ErrMalformed, "another document")

	require.NoError(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", root.ID(), t0))))
	back := livePointer(t, inst, "doc")
	require.Equal(t, root.ID(), back.DirID)
	require.Equal(t, "Plan.docs-note", back.DocName)

	// The folder kept went with the move back: once the person removed the
	// pointer, a redelivery does not make it again.
	// Another answer to the same move (its event read twice) finds the
	// pointer back: done, and the first answer keeps its mark.
	require.NoError(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", root.ID(), t0.Add(time.Second)))))
	require.Len(t, pointersOf(t, inst, "doc"), 1)
	kept, err := readMovedOut(inst, movedOutID(docsMime, root.ID(), "doc"))
	require.NoError(t, err)
	require.Equal(t, t0.Format(time.RFC3339Nano), kept.taken)
	// Without the pointer, another move back is refused.
	require.NoError(t, inst.VFS().DestroyFile(back))
	require.ErrorIs(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", root.ID(), t0.Add(2*time.Second)))), rabbitmq.ErrMalformed)
	require.Empty(t, pointersOf(t, inst, "doc"))
	// The same command again is done: it writes nothing.
	require.NoError(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", root.ID(), t0))))
	require.Empty(t, pointersOf(t, inst, "doc"))
}

// Two pointers of one document leave the same folder, and the app refuses
// both moves: the first answer puts one back, the second finds it there.
func TestTwoPointersOfOneDocumentRefusedBringOneBack(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	s, root := ownedDrive(t, inst)
	t0 := time.Now().Add(time.Second).UTC()

	for _, p := range []*vfs.FileDoc{
		pointerFile(t, inst, root.ID(), "Plan.docs-note", "alone"),
		pointerFile(t, inst, root.ID(), "Plan bis.docs-note", "alone"),
	} {
		require.NoError(t, RecordMovedOut(inst, p))
		require.NoError(t, fs.DestroyFile(p))
	}
	first := moveBackAcrossOf(inst.Domain, "alone", "Plan.docs-note", root.ID(), t0)
	second := moveBackAcrossOf(inst.Domain, "alone", "Plan bis.docs-note", root.ID(), t0.Add(time.Second))
	for _, b := range []string{first, second, first, second} {
		require.NoError(t, deliver(batchOf(b)))
		require.Len(t, pointersOf(t, inst, "alone"), 1)
	}
	require.Equal(t, root.ID(), livePointer(t, inst, "alone").DirID)

	folder, err := vfs.Mkdir(fs, "/Team/Folder", nil)
	require.NoError(t, err)
	moved := movedTree(folder)
	for _, name := range []string{"Plan.docs-note", "Plan bis.docs-note"} {
		require.NoError(t, RecordMovedOutWithFolder(inst, pointerFile(t, inst, folder.ID(), name, "with-folder"), s.SID, moved))
	}
	require.NoError(t, fs.DestroyDirAndContent(folder, fs.EnsureErased))
	first = moveBackAcrossOf(inst.Domain, "with-folder", "Plan.docs-note", folder.ID(), t0)
	second = moveBackAcrossOf(inst.Domain, "with-folder", "Plan bis.docs-note", folder.ID(), t0.Add(time.Second))
	for _, b := range []string{first, second, first, second} {
		require.NoError(t, deliver(batchOf(b)))
		require.Len(t, pointersOf(t, inst, "with-folder"), 1)
	}
	require.Equal(t, root.ID(), livePointer(t, inst, "with-folder").DirID)
}

// A pointer of the document already in the folder (moved back by a person,
// or a second quick move) is the one the move back keeps.
func TestAMoveBackAcrossKeepsTheLivePointerThere(t *testing.T) {
	inst := pointerInstance(t)
	_, root := ownedDrive(t, inst)
	left := pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc")
	require.NoError(t, RecordMovedOut(inst, left))
	require.NoError(t, inst.VFS().DestroyFile(left))
	there := pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc")
	t0 := time.Now().Add(time.Second).UTC()

	require.NoError(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", root.ID(), t0))))
	require.Equal(t, there.ID(), livePointer(t, inst, "doc").ID())
	kept, err := readMovedOut(inst, movedOutID(docsMime, root.ID(), "doc"))
	require.NoError(t, err)
	require.Equal(t, t0.Format(time.RFC3339Nano), kept.taken, "the folder kept is used")

	// In a drive, a pointer in another folder of the same drive is enough.
	sub, err := vfs.Mkdir(inst.VFS(), root.Fullpath+"/Sub", nil)
	require.NoError(t, err)
	gone := pointerFile(t, inst, sub.ID(), "Plan.docs-note", "other")
	require.NoError(t, RecordMovedOut(inst, gone))
	require.NoError(t, inst.VFS().DestroyFile(gone))
	elsewhere := pointerFile(t, inst, root.ID(), "Elsewhere.docs-note", "other")
	require.NoError(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "other", "Plan.docs-note", sub.ID(), t0))))
	require.Equal(t, elsewhere.ID(), livePointer(t, inst, "other").ID())
}

// In the personal space, a pointer anywhere is enough: a personal ensure made
// it again in the folder of the app.
func TestAMoveBackAcrossKeepsAPersonalPointerAnywhere(t *testing.T) {
	inst := pointerInstance(t)
	t0 := time.Now().Add(time.Second).UTC()
	plans, err := vfs.Mkdir(inst.VFS(), "/Plans", nil)
	require.NoError(t, err)
	mine := pointerFile(t, inst, plans.ID(), "Mine.docs-note", "mine")
	require.NoError(t, RecordMovedOut(inst, mine))
	require.NoError(t, inst.VFS().DestroyFile(mine))
	require.NoError(t, deliver(batchOf(ensureOf(inst, "mine", "Mine.docs-note", "editor"))))
	again := livePointer(t, inst, "mine")
	require.NoError(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "mine", "Mine.docs-note", plans.ID(), t0))))
	require.Equal(t, again.ID(), livePointer(t, inst, "mine").ID())
}

// A command read before the pointer left a personal folder does not put it
// back; one read after does, even by a clock a few seconds late.
func TestAMoveBackAcrossReadBeforeTheMoveIsRefused(t *testing.T) {
	inst := pointerInstance(t)
	plans, err := vfs.Mkdir(inst.VFS(), "/Plans", nil)
	require.NoError(t, err)
	left := pointerFile(t, inst, plans.ID(), "Plan.docs-note", "doc")
	require.NoError(t, RecordMovedOut(inst, left))
	require.NoError(t, inst.VFS().DestroyFile(left))
	require.ErrorIs(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", plans.ID(), time.Now().Add(-time.Hour)))), rabbitmq.ErrMalformed)
	require.Empty(t, pointersOf(t, inst, "doc"))

	require.NoError(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", plans.ID(), time.Now().Add(-moveBackSkew/2)))))
	require.Equal(t, plans.ID(), livePointer(t, inst, "doc").DirID)
}

// Without pointers.commands, the app is not told and nothing is kept.
func TestNoFolderKeptWithoutCommands(t *testing.T) {
	inst := pointerInstance(t)
	left := pointerFile(t, inst, consts.RootDirID, "Plan.docs-note", "doc")
	conf := config.GetConfig()
	conf.PointerCommands = false
	require.NoError(t, RecordMovedOut(inst, left))
	conf.PointerCommands = true
	kept, err := readAsOf(inst, movedOutID(docsMime, consts.RootDirID, "doc"))
	require.NoError(t, err)
	require.True(t, kept.IsZero())
}

// The side service sends the remove of the arrival and the move back in one
// batch. A move back refused keeps the pointer where it arrived.
func TestARefusedMoveBackKeepsThePointerWhereItArrived(t *testing.T) {
	inst := pointerInstance(t)
	_, root := ownedDrive(t, inst)
	member := testutils.NewSetup(t, t.Name()+"member").GetTestInstance()
	installPointerApp(t, member, "docsng", docsMime)
	arrived := pointerFile(t, member, consts.RootDirID, "Plan.docs-note", "doc")
	t0 := time.Now().Add(time.Second).UTC()

	// No folder kept on the instance it left.
	remove := fileGestureOf(member, OpRemove, "doc", arrived.ID(), t0)
	require.ErrorIs(t, deliver(batchOf(remove, moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", root.ID(), t0))), rabbitmq.ErrMalformed)
	require.Equal(t, arrived.ID(), livePointer(t, member, "doc").ID())

	// The folder left is gone.
	left := pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc")
	require.NoError(t, RecordMovedOut(inst, left))
	require.NoError(t, inst.VFS().DestroyFile(left))
	gone, err := vfs.Mkdir(inst.VFS(), "/Gone", nil)
	require.NoError(t, err)
	gonePointer := pointerFile(t, inst, gone.ID(), "Plan.docs-note", "doc")
	require.NoError(t, RecordMovedOut(inst, gonePointer))
	require.NoError(t, inst.VFS().DestroyFile(gonePointer))
	require.NoError(t, inst.VFS().DestroyDirAndContent(gone, func(vfs.TrashJournal) error { return nil }))
	require.ErrorIs(t, deliver(batchOf(remove, moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", gone.ID(), t0))), rabbitmq.ErrMalformed)
	require.Equal(t, arrived.ID(), livePointer(t, member, "doc").ID())

	// The folder left is in the trash.
	trashed, err := vfs.Mkdir(inst.VFS(), "/Trashed", nil)
	require.NoError(t, err)
	trashedPointer := pointerFile(t, inst, trashed.ID(), "Plan.docs-note", "doc")
	require.NoError(t, RecordMovedOut(inst, trashedPointer))
	require.NoError(t, inst.VFS().DestroyFile(trashedPointer))
	_, err = vfs.TrashDir(inst.VFS(), trashed)
	require.NoError(t, err)
	require.ErrorIs(t, deliver(batchOf(remove, moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", trashed.ID(), t0))), rabbitmq.ErrMalformed)
	require.Equal(t, arrived.ID(), livePointer(t, member, "doc").ID())

	// Put back: the arrival goes.
	require.NoError(t, deliver(batchOf(remove, moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", root.ID(), t0))))
	require.Empty(t, pointersOf(t, member, "doc"))
	require.Equal(t, root.ID(), livePointer(t, inst, "doc").DirID)
}

// Known behaviour: the stack cannot tell a remove sent alone from any other,
// so one that lost its move back takes the pointer out of both instances.
// The side services never split the pair.
func TestARemoveWithoutItsMoveBackTakesThePointerOutOfBothInstances(t *testing.T) {
	inst := pointerInstance(t)
	_, root := ownedDrive(t, inst)
	member := testutils.NewSetup(t, t.Name()+"member").GetTestInstance()
	installPointerApp(t, member, "docsng", docsMime)
	arrived := pointerFile(t, member, consts.RootDirID, "Plan.docs-note", "doc")
	t0 := time.Now().Add(time.Second).UTC()

	remove := fileGestureOf(member, OpRemove, "doc", arrived.ID(), t0)
	require.ErrorIs(t, deliver(batchOf(remove, moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", root.ID(), t0))), rabbitmq.ErrMalformed)
	require.Equal(t, arrived.ID(), livePointer(t, member, "doc").ID())

	require.NoError(t, deliver(batchOf(remove)))
	require.Empty(t, pointersOf(t, member, "doc"))
	require.Empty(t, pointersOf(t, inst, "doc"))
}

// A folder kept more than a day lets no move back, and goes with the next
// move out.
func TestAFolderKeptExpires(t *testing.T) {
	inst := pointerInstance(t)
	_, root := ownedDrive(t, inst)
	old := movedOutID(docsMime, root.ID(), "doc")
	_, err := writeAsOf(inst, old, time.Now().Add(-movedOutFor-time.Minute))
	require.NoError(t, err)
	t0 := time.Now().Add(time.Second).UTC()
	require.ErrorIs(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", root.ID(), t0))), rabbitmq.ErrMalformed)
	require.Empty(t, pointersOf(t, inst, "doc"))

	other := pointerFile(t, inst, root.ID(), "Other.docs-note", "other")
	require.NoError(t, RecordMovedOut(inst, other))
	left, err := readAsOf(inst, old)
	require.NoError(t, err)
	require.True(t, left.IsZero(), "purged")
	left, err = readAsOf(inst, movedOutID(docsMime, root.ID(), "other"))
	require.NoError(t, err)
	require.False(t, left.IsZero())
}
