package pointer

import (
	"slices"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/stretchr/testify/require"
)

// movedTree is the set of the folders a folder move takes, as the move route
// keys them: the source folder IDs.
func movedTree(dirs ...*vfs.DirDoc) map[string]string {
	moved := map[string]string{}
	for _, d := range dirs {
		moved[d.ID()] = "dest-" + d.ID()
	}
	return moved
}

// An editor moves a folder out of the drive to another instance, and the app
// refuses it for each of its documents: the folders went with the move, so
// each pointer comes back at the root of the drive, flat, under a free name.
func TestPointersMovedWithTheirFolderComeBackAtTheRootOfTheDrive(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	s, root := ownedDrive(t, inst)
	folder, err := vfs.Mkdir(fs, "/Team/Folder", nil)
	require.NoError(t, err)
	sub, err := vfs.Mkdir(fs, "/Team/Folder/Sub", nil)
	require.NoError(t, err)
	pointerFile(t, inst, root.ID(), "Plan.docs-note", "already-there")
	first := pointerFile(t, inst, folder.ID(), "Plan.docs-note", "first")
	second := pointerFile(t, inst, sub.ID(), "Plan.docs-note", "second")
	third := pointerFile(t, inst, sub.ID(), "Notes.docs-note", "third")
	t0 := time.Now().Add(time.Second).UTC()
	backs := []string{
		moveBackAcrossOf(inst.Domain, "first", "Plan.docs-note", folder.ID(), t0),
		moveBackAcrossOf(inst.Domain, "second", "Plan.docs-note", sub.ID(), t0),
		moveBackAcrossOf(inst.Domain, "third", "Notes.docs-note", sub.ID(), t0),
	}

	// Nothing kept by the move: refused, as a move back without its record.
	require.NoError(t, fs.DestroyFile(first))
	require.ErrorIs(t, deliver(batchOf(backs[0])), rabbitmq.ErrMalformed)
	require.Empty(t, pointersOf(t, inst, "first"))

	moved := movedTree(folder, sub)
	for _, f := range []*vfs.FileDoc{first, second, third} {
		require.NoError(t, RecordMovedOutWithFolder(inst, f, s.SID, moved))
	}
	require.NoError(t, fs.DestroyDirAndContent(folder, fs.EnsureErased))

	require.NoError(t, deliver(batchOf(backs...)))
	var names []string
	for _, doc := range []string{"first", "second", "third"} {
		back := livePointer(t, inst, doc)
		require.Equal(t, root.ID(), back.DirID, doc)
		names = append(names, back.DocName)
	}
	require.Equal(t, "Notes.docs-note", names[2])
	require.NotEqual(t, names[0], names[1], "two documents of the same name")
	require.NotContains(t, names[:2], "Plan.docs-note", "the name of the pointer already at the root")

	// The batch comes again, as when its remove failed on the other instance:
	// its commands are done, and write nothing more.
	require.NoError(t, deliver(batchOf(backs...)))
	for _, doc := range []string{"first", "second", "third"} {
		require.Len(t, pointersOf(t, inst, doc), 1)
	}
	// Another answer to the same move, read later, finds the pointer back:
	// done, and writes nothing.
	require.NoError(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "first", "Plan.docs-note", folder.ID(), t0.Add(time.Second)))))
	require.Len(t, pointersOf(t, inst, "first"), 1)

	// The person moves one pointer off the root and deletes another: the same
	// commands again write nothing.
	elsewhere, err := vfs.Mkdir(fs, "/Team/Elsewhere", nil)
	require.NoError(t, err)
	second = livePointer(t, inst, "second")
	elsewhereID := elsewhere.ID()
	_, err = vfs.ModifyFileMetadata(fs, second, &vfs.DocPatch{DirID: &elsewhereID})
	require.NoError(t, err)
	require.NoError(t, fs.DestroyFile(livePointer(t, inst, "third")))
	require.NoError(t, deliver(batchOf(backs...)))
	require.Equal(t, elsewhere.ID(), livePointer(t, inst, "second").DirID)
	require.Empty(t, pointersOf(t, inst, "third"))
}

// The refusal can arrive while the move still runs, the folders it left
// still there: the pointer goes to the root of the drive, not to the folder
// the move destroys right after.
func TestARefusalReadDuringTheMoveOfItsFolderSurvivesIt(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	s, root := ownedDrive(t, inst)
	folder, err := vfs.Mkdir(fs, "/Team/Folder", nil)
	require.NoError(t, err)
	left := pointerFile(t, inst, folder.ID(), "Plan.docs-note", "doc")
	require.NoError(t, RecordMovedOutWithFolder(inst, left, s.SID, movedTree(folder)))
	require.NoError(t, fs.DestroyFile(left))

	require.NoError(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", folder.ID(), time.Now().Add(time.Second).UTC()))))
	require.NoError(t, fs.DestroyDirAndContent(folder, fs.EnsureErased))
	require.Equal(t, root.ID(), livePointer(t, inst, "doc").DirID)
}

// A folder move that failed after its record leaves the folder where it
// was: the pointer moved alone from it afterwards comes back in that folder.
func TestAPointerMovedAloneAfterAFailedFolderMoveComesBackInItsFolder(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	s, _ := ownedDrive(t, inst)
	folder, err := vfs.Mkdir(fs, "/Team/Folder", nil)
	require.NoError(t, err)
	left := pointerFile(t, inst, folder.ID(), "Plan.docs-note", "doc")
	require.NoError(t, RecordMovedOutWithFolder(inst, left, s.SID, movedTree(folder)))

	require.NoError(t, RecordMovedOut(inst, left))
	require.NoError(t, fs.DestroyFile(left))
	require.NoError(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", folder.ID(), time.Now().Add(time.Second).UTC()))))
	require.Equal(t, folder.ID(), livePointer(t, inst, "doc").DirID)
}

// In a drive nested in another, the pointer comes back at the root of the
// closest one: nobody who could not read its folder reads it there, and the
// members of the nested drive alone keep it.
func TestAPointerOfANestedDriveComesBackAtItsRoot(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	outer, outerRoot := ownedDrive(t, inst)
	innerRoot, err := vfs.Mkdir(fs, "/Team/Inner", nil)
	require.NoError(t, err)
	inner := &sharing.Sharing{Owner: true, Active: true, Drive: true, Description: "Inner",
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{innerRoot.ID()}}},
		Members: []sharing.Member{
			{Status: sharing.MemberStatusOwner, Instance: inst.PageURL("", nil), Email: "alice@example.com"},
			{Status: sharing.MemberStatusReady, Instance: "https://erin.example.net", Email: "erin@example.com"},
		}}
	require.NoError(t, couchdb.CreateDoc(inst, inner))
	for _, ref := range []struct {
		dir *vfs.DirDoc
		s   *sharing.Sharing
	}{{outerRoot, outer}, {innerRoot, inner}} {
		dir, err := fs.DirByID(ref.dir.ID())
		require.NoError(t, err)
		updated := dir.Clone().(*vfs.DirDoc)
		updated.AddReferencedBy(couchdb.DocReference{Type: consts.Sharings, ID: ref.s.SID})
		require.NoError(t, fs.UpdateDirDoc(dir, updated))
	}
	folder, err := vfs.Mkdir(fs, "/Team/Inner/Folder", nil)
	require.NoError(t, err)
	readers := func(id string) []string {
		recipients, err := sharing.NewAccessResolver(inst).EffectiveRecipients(id)
		require.NoError(t, err)
		var emails []string
		for _, r := range recipients {
			emails = append(emails, r.Email)
		}
		return emails
	}
	before := readers(folder.ID())
	require.Contains(t, before, "erin@example.com")

	drive, known, err := DriveAbove(inst, folder.ID())
	require.NoError(t, err)
	require.True(t, known)
	require.Equal(t, inner.SID, drive)
	left := pointerFile(t, inst, folder.ID(), "Plan.docs-note", "doc")
	require.NoError(t, RecordMovedOutWithFolder(inst, left, drive, movedTree(folder)))
	require.NoError(t, fs.DestroyDirAndContent(folder, fs.EnsureErased))
	require.NoError(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", folder.ID(), time.Now().Add(time.Second).UTC()))))

	back := livePointer(t, inst, "doc")
	require.Equal(t, innerRoot.ID(), back.DirID)
	after := readers(back.ID())
	require.Contains(t, after, "erin@example.com", "the member of the nested drive alone keeps it")
	for _, email := range after {
		require.True(t, slices.Contains(before, email), "%s could not read its folder", email)
	}
}

// refusedWhileItMoves checks that a folder move that keeps nothing for the
// pointer of "doc" leaves no older record either: a refusal read while the
// move runs is refused, and writes nothing in the folder about to go.
func refusedWhileItMoves(t *testing.T, inst *instance.Instance, folder *vfs.DirDoc) {
	t.Helper()
	kept, err := readMovedOut(inst, movedOutID(docsMime, folder.ID(), "doc"))
	require.NoError(t, err)
	require.Equal(t, movedOut{}, kept, "nothing kept, not even an older record")
	require.NoError(t, inst.VFS().DestroyFile(livePointer(t, inst, "doc")))
	require.ErrorIs(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", folder.ID(), time.Now().Add(time.Second).UTC()))), rabbitmq.ErrMalformed)
	require.Empty(t, pointersOf(t, inst, "doc"))
}

// No root to come back to: the drive is revoked, its root went with the
// move, or is gone since. The move back is refused, as before.
func TestAPointerMovedWithItsFolderStaysWhereItArrivedWithoutItsRoot(t *testing.T) {
	t.Run("the drive is revoked", func(t *testing.T) {
		inst := pointerInstance(t)
		s, _ := ownedDrive(t, inst)
		folder, err := vfs.Mkdir(inst.VFS(), "/Team/Folder", nil)
		require.NoError(t, err)
		left := pointerFile(t, inst, folder.ID(), "Plan.docs-note", "doc")
		require.NoError(t, RecordMovedOutWithFolder(inst, left, s.SID, movedTree(folder)))
		require.NoError(t, inst.VFS().DestroyDirAndContent(folder, inst.VFS().EnsureErased))
		s.Active = false
		require.NoError(t, couchdb.UpdateDoc(inst, s))

		require.ErrorIs(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", folder.ID(), time.Now().Add(time.Second).UTC()))), rabbitmq.ErrMalformed)
		require.Empty(t, pointersOf(t, inst, "doc"))
	})

	t.Run("the drive is deleted", func(t *testing.T) {
		inst := pointerInstance(t)
		s, _ := ownedDrive(t, inst)
		folder, err := vfs.Mkdir(inst.VFS(), "/Team/Folder", nil)
		require.NoError(t, err)
		left := pointerFile(t, inst, folder.ID(), "Plan.docs-note", "doc")
		require.NoError(t, RecordMovedOutWithFolder(inst, left, s.SID, movedTree(folder)))
		require.NoError(t, inst.VFS().DestroyDirAndContent(folder, inst.VFS().EnsureErased))
		require.NoError(t, couchdb.DeleteDoc(inst, s))

		require.ErrorIs(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", folder.ID(), time.Now().Add(time.Second).UTC()))), rabbitmq.ErrMalformed)
		require.Empty(t, pointersOf(t, inst, "doc"))
	})

	t.Run("the root went with the move", func(t *testing.T) {
		inst := pointerInstance(t)
		fs := inst.VFS()
		ownedDrive(t, inst)
		innerRoot, err := vfs.Mkdir(fs, "/Team/Inner", nil)
		require.NoError(t, err)
		inner := &sharing.Sharing{Owner: true, Active: true, Drive: true, Description: "Inner",
			Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{innerRoot.ID()}}}}
		require.NoError(t, couchdb.CreateDoc(inst, inner))
		left := pointerFile(t, inst, innerRoot.ID(), "Plan.docs-note", "doc")
		// A move of the pointer alone, less than a day ago, kept this folder.
		require.NoError(t, RecordMovedOut(inst, left))
		// The editor moves /Team/Inner itself: the nested drive goes with it.
		require.NoError(t, RecordMovedOutWithFolder(inst, left, inner.SID, movedTree(innerRoot)))
		refusedWhileItMoves(t, inst, innerRoot)
	})

	t.Run("the drive above is unknown", func(t *testing.T) {
		inst := pointerInstance(t)
		plans, err := vfs.Mkdir(inst.VFS(), "/Plans", nil)
		require.NoError(t, err)
		left := pointerFile(t, inst, plans.ID(), "Plan.docs-note", "doc")
		require.NoError(t, RecordMovedOut(inst, left))
		require.NoError(t, RecordMovedOutWithFolder(inst, left, "", movedTree(plans)))
		refusedWhileItMoves(t, inst, plans)
	})

	t.Run("the root is in the trash", func(t *testing.T) {
		inst := pointerInstance(t)
		fs := inst.VFS()
		s, root := ownedDrive(t, inst)
		folder, err := vfs.Mkdir(fs, "/Team/Folder", nil)
		require.NoError(t, err)
		left := pointerFile(t, inst, folder.ID(), "Plan.docs-note", "doc")
		require.NoError(t, RecordMovedOutWithFolder(inst, left, s.SID, movedTree(folder)))
		require.NoError(t, fs.DestroyDirAndContent(folder, fs.EnsureErased))
		_, err = vfs.TrashDir(fs, root)
		require.NoError(t, err)

		require.ErrorIs(t, deliver(batchOf(moveBackAcrossOf(inst.Domain, "doc", "Plan.docs-note", folder.ID(), time.Now().Add(time.Second).UTC()))), rabbitmq.ErrMalformed)
		require.Empty(t, pointersOf(t, inst, "doc"))
	})
}
