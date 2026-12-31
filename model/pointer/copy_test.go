package pointer

import (
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/gofrs/uuid/v5"
	"github.com/stretchr/testify/require"
)

// pendingCopy is the copy of a pointer of doc, waiting for its own document.
func pendingCopy(t *testing.T, inst *instance.Instance, dirID, name, doc string) *vfs.FileDoc {
	t.Helper()
	file, err := vfs.NewFileDoc(name, dirID, 0, nil, docsMime, "", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	file.SetNewPointer(vfs.Pointer{ExternalID: doc, Role: "editor", CopyOf: doc})
	file.CozyMetadata = vfs.NewCozyMetadata(inst.PageURL("/", nil))
	f, err := inst.VFS().CreateFile(file, nil)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	return file
}

// The commands the side service sends at 88c8e78 for a copy (drive-events.ts,
// takeCopy): the ensure of the new document Docs made, dated by the event,
// or the trash or the remove of the file, under the document copied.
func takeInOf(inst *instance.Instance, copyDoc, fileID, name string, asOf time.Time) string {
	return commandOf(inst, OpEnsure, copyDoc, asOf, fmt.Sprintf(`,"fileId":%q,"name":%q,"role":"owner","onlyIfExists":true`, fileID, name))
}

func TestTheAppTakesInACopy(t *testing.T) {
	inst := pointerInstance(t)
	copied := pendingCopy(t, inst, consts.RootDirID, "Plan (copy).docs-note", "doc")
	t0 := time.Now().Add(time.Second).UTC()
	// A personal sync between the copy and the answer does not hold it back.
	require.NoError(t, deliver(batchOf(syncOf(inst, t0.Add(time.Second)))))

	require.NoError(t, deliver(batchOf(takeInOf(inst, "copy-doc", copied.ID(), "Plan copy.docs-note", t0))))
	taken := storedFile(t, inst, copied.ID())
	require.Equal(t, "copy-doc", taken.Pointer.ExternalID)
	require.Equal(t, "owner", taken.Pointer.Role)
	require.Empty(t, taken.Pointer.CopyOf)
	require.Equal(t, "Plan copy.docs-note", taken.DocName)
	require.Equal(t, docsMime, taken.Mime)

	// Under the document copied, it would become the original: refused.
	other := pendingCopy(t, inst, consts.RootDirID, "Other (copy).docs-note", "doc")
	require.ErrorIs(t, deliver(batchOf(takeInOf(inst, "doc", other.ID(), "Other.docs-note", t0))), rabbitmq.ErrMalformed)
	require.Equal(t, "doc", storedFile(t, inst, other.ID()).Pointer.CopyOf)

	// A redelivery changes nothing.
	require.NoError(t, deliver(batchOf(takeInOf(inst, "copy-doc", copied.ID(), "Plan copy.docs-note", t0))))
	require.Equal(t, taken.Rev(), storedFile(t, inst, copied.ID()).Rev())
}

// The reconciliation of the new document can come before the take-in: the
// pointer the stack made for it gives way to the copy.
func TestAPointerMadeBeforeTheTakeInGivesWay(t *testing.T) {
	inst := pointerInstance(t)
	copied := pendingCopy(t, inst, consts.RootDirID, "Plan copy.docs-note", "doc")
	t0 := time.Now().Add(time.Second).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "copy-doc", "Plan copy.docs-note", t0))))
	require.Len(t, pointersOf(t, inst, "copy-doc"), 1)

	require.NoError(t, deliver(batchOf(takeInOf(inst, "copy-doc", copied.ID(), "Plan copy.docs-note", t0))))
	pointers := pointersOf(t, inst, "copy-doc")
	require.Len(t, pointers, 1)
	require.Equal(t, copied.ID(), pointers[0].ID())
	require.Empty(t, pointers[0].Pointer.CopyOf)
}

// renamedByThePerson writes the file as the routes do, dating updatedAt.
func renamedByThePerson(t *testing.T, inst *instance.Instance, file *vfs.FileDoc, name string, at time.Time) {
	t.Helper()
	file.CozyMetadata.UpdatedAt = at
	_, err := vfs.ModifyFileMetadata(inst.VFS(), file, &vfs.DocPatch{Name: &name})
	require.NoError(t, err)
}

// A pointer the stack made for the new document, that the person renamed,
// trashed or moved since, is a gesture of the person: it stays, and the
// take-in changes nothing, as for a file changed in Drive since the read.
// Trashed, the pointer gives way: restored, it would make two.
func TestThePersonsPointerOfTheNewDocumentWins(t *testing.T) {
	inst := pointerInstance(t)
	copied := pendingCopy(t, inst, consts.RootDirID, "Plan copy.docs-note", "doc")
	t0 := time.Now().Add(time.Second).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "mine", "Mine.docs-note", t0))))
	renamedByThePerson(t, inst, pointersOf(t, inst, "mine")[0], "Kept.docs-note", time.Now().Add(time.Minute))
	require.NoError(t, deliver(batchOf(takeInOf(inst, "mine", copied.ID(), "Plan copy.docs-note", t0))))
	require.Equal(t, "doc", storedFile(t, inst, copied.ID()).Pointer.CopyOf)
	kept := pointersOf(t, inst, "mine")
	require.Len(t, kept, 1)
	require.Equal(t, "Kept.docs-note", kept[0].DocName)

	// The asOf of the service ahead of the clock of the stack: a rename
	// right after the write is a gesture all the same.
	ahead := time.Now().Add(3 * time.Minute).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "ahead", "Ahead.docs-note", ahead))))
	renamedByThePerson(t, inst, pointersOf(t, inst, "ahead")[0], "Renamed.docs-note", time.Now())
	other := pendingCopy(t, inst, consts.RootDirID, "Other copy.docs-note", "doc")
	require.NoError(t, deliver(batchOf(takeInOf(inst, "ahead", other.ID(), "Other copy.docs-note", ahead))))
	require.Equal(t, "doc", storedFile(t, inst, other.ID()).Pointer.CopyOf)
	require.Len(t, pointersOf(t, inst, "ahead"), 1)

	third := pendingCopy(t, inst, consts.RootDirID, "Third copy.docs-note", "doc")
	require.NoError(t, deliver(batchOf(ensureAt(inst, "trashed", "Trashed.docs-note", t0))))
	trashed := pointersOf(t, inst, "trashed")[0]
	trashed.CozyMetadata.UpdatedAt = time.Now().Add(time.Minute)
	_, err := vfs.TrashFile(inst.VFS(), trashed)
	require.NoError(t, err)
	require.NoError(t, deliver(batchOf(takeInOf(inst, "trashed", third.ID(), "Third copy.docs-note", t0))))
	pointers := pointersOf(t, inst, "trashed")
	require.Len(t, pointers, 1)
	require.Equal(t, third.ID(), pointers[0].ID())
}

// Only the empty pointer the app's reconciliation made, without versions,
// gives way: each criterion holds one that stays.
func TestOnlyAnEmptyPointerOfTheAppGivesWay(t *testing.T) {
	inst := pointerInstance(t)
	t0 := time.Now().Add(time.Second).UTC()
	made := func(doc string) (*vfs.FileDoc, *vfs.FileDoc) {
		copied := pendingCopy(t, inst, consts.RootDirID, doc+" copy.docs-note", "doc")
		require.NoError(t, deliver(batchOf(ensureAt(inst, doc, doc+".docs-note", t0))))
		return copied, pointersOf(t, inst, doc)[0]
	}
	// No route wrote it: only the criterion under test tells.
	unwritten := func(f *vfs.FileDoc) {
		stored := storedFile(t, inst, f.ID())
		require.True(t, stored.CozyMetadata.UpdatedAt.Equal(stored.CozyMetadata.CreatedAt))
	}

	// Made by another app: no reconciliation of this one, a refusal.
	copied, other := made("other")
	other.CozyMetadata.CreatedByApp = "another-app"
	require.NoError(t, couchdb.UpdateDoc(inst, other))
	unwritten(other)
	require.ErrorIs(t, deliver(batchOf(takeInOf(inst, "other", copied.ID(), "Other.docs-note", t0))), rabbitmq.ErrMalformed)
	require.Len(t, pointersOf(t, inst, "other"), 1)
	require.Equal(t, "doc", storedFile(t, inst, copied.ID()).Pointer.CopyOf)

	// With a content, and no version.
	copied, full := made("full")
	writeContent(t, inst, full, "Hello")
	versions, err := vfs.VersionsFor(inst, full.ID())
	require.NoError(t, err)
	for _, v := range versions {
		require.NoError(t, couchdb.DeleteDoc(inst, v))
	}
	unwritten(full)
	require.NoError(t, deliver(batchOf(takeInOf(inst, "full", copied.ID(), "Full.docs-note", t0))))
	require.Equal(t, "Hello", readContent(t, inst, full.ID()))
	require.Len(t, pointersOf(t, inst, "full"), 1)
	require.Equal(t, "doc", storedFile(t, inst, copied.ID()).Pointer.CopyOf)

	// Empty, with an older content kept as a version.
	copied, versioned := made("versioned")
	versioned = writeContent(t, inst, writeContent(t, inst, versioned, "Draft"), "")
	unwritten(versioned)
	require.NoError(t, deliver(batchOf(takeInOf(inst, "versioned", copied.ID(), "Versioned.docs-note", t0))))
	kept := pointersOf(t, inst, "versioned")
	require.Len(t, kept, 1)
	require.Equal(t, versioned.ID(), kept[0].ID())
	require.Equal(t, "doc", storedFile(t, inst, copied.ID()).Pointer.CopyOf)

	// Made by the stack where the person chose, as a creation from a
	// folder of Drive or a move back writes it: under another ID, here the
	// one a move back across instances draws.
	copied = pendingCopy(t, inst, consts.RootDirID, "Chosen copy.docs-note", "doc")
	root, err := inst.VFS().DirByID(consts.RootDirID)
	require.NoError(t, err)
	b := &Batch{App: "docs-side-service", Mime: docsMime}
	backID := uuid.NewV5(pointerNamespace, "back\x00"+docsMime+"\x00chosen\x00"+root.ID()+"\x00"+t0.Format(time.RFC3339Nano)).String()
	chosen, err := writePointer(inst, b, &BatchItem{DocExternalID: "chosen", Name: "Chosen.docs-note", AsOf: t0}, root,
		backID, func() (bool, error) { return false, nil })
	require.NoError(t, err)
	unwritten(chosen)
	require.NoError(t, deliver(batchOf(takeInOf(inst, "chosen", copied.ID(), "Chosen copy.docs-note", t0))))
	require.Len(t, pointersOf(t, inst, "chosen"), 1)
	require.Equal(t, "doc", storedFile(t, inst, copied.ID()).Pointer.CopyOf)
}

// The pointer of the reconciliation, moved by the person into the drive of
// the copy, is a gesture too: it stays, and the take-in changes nothing.
func TestThePersonsPointerMovedIntoTheDriveOfTheCopyWins(t *testing.T) {
	inst := pointerInstance(t)
	_, root := ownedDrive(t, inst)
	copied := pendingCopy(t, inst, root.ID(), "Team copy.docs-note", "doc")
	t0 := time.Now().Add(time.Second).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "moved", "Moved.docs-note", t0))))
	mine := pointersOf(t, inst, "moved")[0]
	mine.CozyMetadata.UpdatedAt = time.Now().Add(time.Minute)
	dirID := root.ID()
	_, err := vfs.ModifyFileMetadata(inst.VFS(), mine, &vfs.DocPatch{DirID: &dirID})
	require.NoError(t, err)

	require.NoError(t, deliver(batchOf(takeInOf(inst, "moved", copied.ID(), "Team copy.docs-note", t0))))
	require.Equal(t, "doc", storedFile(t, inst, copied.ID()).Pointer.CopyOf)
	kept := pointersOf(t, inst, "moved")
	require.Len(t, kept, 1)
	require.Equal(t, root.ID(), kept[0].DirID)
}

// A copy in a drive is taken in beside a personal pointer of the document
// the person renamed: that one stays in the personal space.
func TestACopyInADriveIsTakenInBesideARenamedPersonalPointer(t *testing.T) {
	inst := pointerInstance(t)
	_, root := ownedDrive(t, inst)
	copied := pendingCopy(t, inst, root.ID(), "Team copy.docs-note", "doc")
	t0 := time.Now().Add(time.Second).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "beside", "Beside.docs-note", t0))))
	mine := pointersOf(t, inst, "beside")[0]
	renamedByThePerson(t, inst, mine, "Mine.docs-note", time.Now().Add(time.Minute))

	require.NoError(t, deliver(batchOf(takeInOf(inst, "beside", copied.ID(), "Team copy.docs-note", t0))))
	taken := storedFile(t, inst, copied.ID())
	require.Equal(t, "beside", taken.Pointer.ExternalID)
	require.Empty(t, taken.Pointer.CopyOf)
	require.Equal(t, "Mine.docs-note", storedFile(t, inst, mine.ID()).DocName)
}

// The clock of the service may be a little behind the one of the stack: a
// pointer dated up to 10 s before the copy is still the one of its
// reconciliation.
func TestTheClockOfTheServiceMayBeBehind(t *testing.T) {
	inst := pointerInstance(t)
	t0 := time.Now().Add(time.Second).UTC()
	copied := pendingCopy(t, inst, consts.RootDirID, "Behind copy.docs-note", "doc")
	made := storedFile(t, inst, copied.ID()).CreatedAt
	require.NoError(t, deliver(batchOf(ensureAt(inst, "behind", "Behind.docs-note", made.Add(-moveBackSkew+time.Second).UTC()))))
	require.NoError(t, deliver(batchOf(takeInOf(inst, "behind", copied.ID(), "Behind copy.docs-note", t0))))
	pointers := pointersOf(t, inst, "behind")
	require.Len(t, pointers, 1)
	require.Equal(t, copied.ID(), pointers[0].ID())

	other := pendingCopy(t, inst, consts.RootDirID, "Before copy.docs-note", "doc")
	made = storedFile(t, inst, other.ID()).CreatedAt
	require.NoError(t, deliver(batchOf(ensureAt(inst, "before", "Before.docs-note", made.Add(-moveBackSkew-time.Second).UTC()))))
	require.ErrorIs(t, deliver(batchOf(takeInOf(inst, "before", other.ID(), "Before copy.docs-note", t0))), rabbitmq.ErrMalformed)
	require.Equal(t, "doc", storedFile(t, inst, other.ID()).Pointer.CopyOf)
}

// A copy is never taken in under a document the person had a pointer of
// before the copy: Docs makes a new document for each copy, so the side
// service is wrong, and the pointer of the person stays.
func TestATakeInUnderADocumentAlreadyThereIsRefused(t *testing.T) {
	inst := pointerInstance(t)
	t0 := time.Now().Add(time.Second).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "old", "Old.docs-note", time.Now().Add(-time.Hour).UTC()))))
	copied := pendingCopy(t, inst, consts.RootDirID, "Plan copy.docs-note", "doc")
	require.ErrorIs(t, deliver(batchOf(takeInOf(inst, "old", copied.ID(), "Plan copy.docs-note", t0))), rabbitmq.ErrMalformed)
	require.Equal(t, "doc", storedFile(t, inst, copied.ID()).Pointer.CopyOf)
	require.Len(t, pointersOf(t, inst, "old"), 1)

	// In a drive: a pointer of the document in that drive.
	_, root := ownedDrive(t, inst)
	inDrive := pendingCopy(t, inst, root.ID(), "Team.docs-note", "team-doc")
	there := pendingCopy(t, inst, root.ID(), "There.docs-note", "x")
	require.NoError(t, deliver(batchOf(takeInOf(inst, "drive-doc", there.ID(), "There.docs-note", t0))))
	require.ErrorIs(t, deliver(batchOf(takeInOf(inst, "drive-doc", inDrive.ID(), "Team.docs-note", t0))), rabbitmq.ErrMalformed)
	require.Equal(t, "team-doc", storedFile(t, inst, inDrive.ID()).Pointer.CopyOf)
}

// The one who copies owns the copy: it holds no role while it waits, and a
// take-in without one makes it owned.
func TestATakeInWithoutRoleMakesTheCopyOwned(t *testing.T) {
	inst := pointerInstance(t)
	src := &vfs.FileDoc{Pointer: &vfs.Pointer{ExternalID: "doc", Role: "owner"}}
	require.Equal(t, &vfs.Pointer{ExternalID: "doc", CopyOf: "doc"}, PendingCopy(src))

	copied := pendingCopy(t, inst, consts.RootDirID, "Plan copy.docs-note", "doc")
	t0 := time.Now().Add(time.Second).UTC()
	require.NoError(t, deliver(batchOf(commandOf(inst, OpEnsure, "copy-doc", t0,
		fmt.Sprintf(`,"fileId":%q,"name":"Plan copy.docs-note","onlyIfExists":true`, copied.ID())))))
	require.Equal(t, "owner", storedFile(t, inst, copied.ID()).Pointer.Role)
}

// A copy in the trash is taken in all the same, and stays there with its
// name; one in no known place, or of another mime type, is not.
func TestWhereACopyIsTakenIn(t *testing.T) {
	inst := pointerInstance(t)
	t0 := time.Now().Add(time.Second).UTC()
	trashed := pendingCopy(t, inst, consts.RootDirID, "Trashed.docs-note", "doc")
	_, err := vfs.TrashFile(inst.VFS(), trashed)
	require.NoError(t, err)
	require.NoError(t, deliver(batchOf(takeInOf(inst, "trashed-doc", trashed.ID(), "Other.docs-note", t0))))
	taken := storedFile(t, inst, trashed.ID())
	require.True(t, taken.Trashed)
	require.Equal(t, "trashed-doc", taken.Pointer.ExternalID)
	require.Empty(t, taken.Pointer.CopyOf)
	require.Equal(t, "Trashed.docs-note", taken.DocName)

	lost, err := vfs.Mkdir(inst.VFS(), "/Lost", nil)
	require.NoError(t, err)
	orphan := pendingCopy(t, inst, lost.ID(), "Orphan.docs-note", "doc")
	require.NoError(t, couchdb.DeleteDoc(inst, lost))
	require.NoError(t, deliver(batchOf(takeInOf(inst, "orphan-doc", orphan.ID(), "Orphan.docs-note", t0))))
	stored := &vfs.FileDoc{}
	require.NoError(t, couchdb.GetDoc(inst, consts.Files, orphan.ID(), stored))
	require.Equal(t, "doc", stored.Pointer.CopyOf)

	plain, err := vfs.NewFileDoc("Plain.txt", consts.RootDirID, 0, nil, "text/plain", "", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	plain.SetNewPointer(vfs.Pointer{ExternalID: "doc", CopyOf: "doc"})
	f, err := inst.VFS().CreateFile(plain, nil)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	require.ErrorIs(t, deliver(batchOf(takeInOf(inst, "plain-doc", plain.ID(), "Plain.docs-note", t0))), rabbitmq.ErrMalformed)
}

// A name the person gave the copy before the answer stays; the identity is
// taken all the same, or the copy would open the original for good.
func TestATakeInKeepsTheNameThePersonGave(t *testing.T) {
	inst := pointerInstance(t)
	before := time.Now().Add(-time.Minute).UTC()
	copied := pendingCopy(t, inst, consts.RootDirID, "Mine.docs-note", "doc")
	require.NoError(t, deliver(batchOf(takeInOf(inst, "copy-doc", copied.ID(), "Plan copy.docs-note", before))))
	taken := storedFile(t, inst, copied.ID())
	require.Equal(t, "copy-doc", taken.Pointer.ExternalID)
	require.Empty(t, taken.Pointer.CopyOf)
	require.Equal(t, "Mine.docs-note", taken.DocName)
}

func TestTheAppTrashesOrRemovesARefusedCopy(t *testing.T) {
	inst := pointerInstance(t)
	copied := pendingCopy(t, inst, consts.RootDirID, "Plan (copy).docs-note", "doc")
	t0 := time.Now().Add(time.Second).UTC()

	// Under another document: refused.
	require.ErrorIs(t, deliver(batchOf(fileGestureOf(inst, OpTrash, "other", copied.ID(), t0))), rabbitmq.ErrMalformed)

	require.NoError(t, deliver(batchOf(fileGestureOf(inst, OpTrash, "doc", copied.ID(), t0))))
	trashed := storedFile(t, inst, copied.ID())
	require.True(t, trashed.Trashed)
	require.Equal(t, "doc", trashed.Pointer.CopyOf, "still a copy, never the original")

	again := pendingCopy(t, inst, consts.RootDirID, "Again.docs-note", "doc")
	require.NoError(t, deliver(batchOf(fileGestureOf(inst, OpRemove, "doc", again.ID(), t0))))
	_, err := inst.VFS().FileByID(again.ID())
	require.ErrorIs(t, err, os.ErrNotExist)
}

// The commands of the document copied never touch its copies.
func TestTheCommandsOfTheSourceLeaveAPendingCopy(t *testing.T) {
	inst := pointerInstance(t)
	copied := pendingCopy(t, inst, consts.RootDirID, "Plan (copy).docs-note", "doc")
	t0 := time.Now().Add(time.Second).UTC()
	require.NoError(t, deliver(batchOf(commandOf(inst, OpRemove, "doc", t0, ""))))
	require.NoError(t, deliver(batchOf(syncOf(inst, t0.Add(time.Second)))))
	kept := storedFile(t, inst, copied.ID())
	require.False(t, kept.Trashed)
	require.Equal(t, "doc", kept.Pointer.CopyOf)
}

// The copy of a pointer is told as file.copied, with the drive it is in, for
// the side service to make the document of the copy.
func TestACopyIsToldWithItsDrive(t *testing.T) {
	inst := pointerInstance(t)
	s, root := ownedDrive(t, inst)
	identity := &vfs.Pointer{ExternalID: "doc", Role: "editor", CopyOf: "doc"}
	item := capture.Item{ID: "copy-id", Type: consts.FileType, Name: "Plan (copy).docs-note", DirID: root.ID(), Mime: docsMime, Pointer: identity}
	e := capture.Event{Action: capture.Created, Item: item, Time: time.Now(),
		Origin: capture.Origin{Actor: capture.Actor{Domain: inst.Domain, Owner: true}}}
	require.True(t, wantsEvent(e))

	msg := moveMessage(t, inst, e)
	require.NotNil(t, msg)
	require.Equal(t, rabbitmq.RoutingKeyDriveFileCopied, msg.Type)
	require.Equal(t, "doc", msg.Data.Metadata["externalId"])
	require.Equal(t, "doc", msg.Data.Metadata["externalCopyOf"])
	require.Equal(t, s.SID, msg.Data.DriveID)
	require.Equal(t, "Team", msg.Data.DriveName)
	require.Equal(t, byOwner, msg.Data.By)

	// In the personal space: no drive.
	e.Item.DirID = consts.RootDirID
	msg = moveMessage(t, inst, e)
	require.NotNil(t, msg)
	require.Empty(t, msg.Data.DriveID)

	// In no known place, its commands would be ignored: not told, or Docs
	// would make a document nothing points to.
	e.Item.DirID = "missing-dir"
	require.Nil(t, moveMessage(t, inst, e))

	// A file created with an identity of its own is no copy.
	e.Item.Pointer = &vfs.Pointer{ExternalID: "doc"}
	require.False(t, wantsEvent(e))

	// Without pointers.commands, no app takes the copy in.
	e.Item.Pointer = identity
	conf := config.GetConfig()
	conf.PointerCommands = false
	defer func() { conf.PointerCommands = true }()
	require.False(t, wantsEvent(e))
}
