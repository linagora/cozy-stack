package pointer

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

func creationTime(t *testing.T) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, creationAsOf)
	require.NoError(t, err)
	return at
}

// otherEvents are the events of the instance other than the creations.
func otherEvents(t *testing.T, inst *instance.Instance) []string {
	t.Helper()
	jobs, err := job.GetAllJobs(inst)
	require.NoError(t, err)
	var types []string
	for _, j := range jobs {
		var msg eventMessage
		if j.WorkerType == WorkerEvents && json.Unmarshal(j.Message, &msg) == nil && msg.Type != rabbitmq.RoutingKeyDriveFileCreated {
			types = append(types, msg.Type)
		}
	}
	return types
}

// An ensure without a folder came first: the creation moves its pointer, that
// nobody touched, to the folder chosen in Drive and tells it with the proof.
func TestACreationMovesTheUntouchedPointerOfAnEnsure(t *testing.T) {
	inst := pointerInstance(t)
	projects, err := vfs.Mkdir(inst.VFS(), "/Projects", nil)
	require.NoError(t, err)
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", creationTime(t).Add(-time.Minute)))))
	made := livePointer(t, inst, "doc")
	require.Equal(t, "/Docs/Plan.docs-note", pathOf(t, inst, made))

	body := batchOf(creationOf(inst, "doc", projects.ID()))
	require.NoError(t, deliver(body))
	moved := livePointer(t, inst, "doc")
	require.Equal(t, made.ID(), moved.ID())
	require.Equal(t, "/Projects/Plan.docs-note", pathOf(t, inst, moved))
	events := createdEvents(t, inst)
	require.Len(t, events, 1)
	require.Equal(t, createdEventID(made.ID()), events[0].ID)
	data := publishedData(t, inst, events[0])
	require.Equal(t, projects.ID(), data["dir_id"])
	require.Equal(t, "proof-of-doc", data["creation_proof"])
	require.Empty(t, otherEvents(t, inst))

	// Sent: a redelivery moves and publishes nothing.
	require.NoError(t, sentPending(inst, moved.ID()))
	require.NoError(t, deliver(body))
	require.Equal(t, moved.Rev(), livePointer(t, inst, "doc").Rev())
	require.Len(t, createdEvents(t, inst), 1)
}

// A sync newer than the creation wrote the pointer: the creation moves it
// all the same. Without a pointer, it still creates none (R4).
func TestACreationMovesThePointerANewerSyncWrote(t *testing.T) {
	inst := pointerInstance(t)
	projects, err := vfs.Mkdir(inst.VFS(), "/Projects", nil)
	require.NoError(t, err)
	require.NoError(t, deliver(batchOf(syncOf(inst, creationTime(t).Add(time.Minute),
		Wanted{DocExternalID: "doc", Name: "Plan.docs-note", Role: "owner"}))))
	require.Equal(t, "/Docs/Plan.docs-note", pathOf(t, inst, livePointer(t, inst, "doc")))

	require.NoError(t, deliver(batchOf(creationOf(inst, "doc", projects.ID()), creationOf(inst, "none", projects.ID()))))
	require.Equal(t, "/Projects/Plan.docs-note", pathOf(t, inst, livePointer(t, inst, "doc")))
	require.Empty(t, pointersOf(t, inst, "none"))
	events := createdEvents(t, inst)
	require.Len(t, events, 1)
	require.Equal(t, "proof-of-doc", events[0].Data.CreationProof)
}

// The move stopped before the record: the next delivery finds the pointer in
// the folder, untouched, and tells it.
func TestACreationThatStoppedAfterTheMoveIsToldAtTheNextDelivery(t *testing.T) {
	inst := pointerInstance(t)
	projects, err := vfs.Mkdir(inst.VFS(), "/Projects", nil)
	require.NoError(t, err)
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", creationTime(t).Add(-time.Minute)))))
	// The move of a delivery that stopped there, as the stack writes it.
	file := livePointer(t, inst, "doc")
	dirID := projects.ID()
	_, err = vfs.ModifyFileMetadata(inst.VFS(), file, &vfs.DocPatch{DirID: &dirID})
	require.NoError(t, err)

	require.NoError(t, deliver(batchOf(creationOf(inst, "doc", projects.ID()))))
	require.Equal(t, file.ID(), livePointer(t, inst, "doc").ID())
	events := createdEvents(t, inst)
	require.Len(t, events, 1)
	require.Equal(t, projects.ID(), publishedData(t, inst, events[0])["dir_id"])
	require.Equal(t, "proof-of-doc", events[0].Data.CreationProof)
}

// A file of the folder takes the name: the pointer gets another. A folder
// that is gone leaves the pointer in the folder of the app, told there.
func TestACreationMovesTheUntouchedPointerUnderAFreeName(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	projects, err := vfs.Mkdir(fs, "/Projects", nil)
	require.NoError(t, err)
	gone, err := vfs.Mkdir(fs, "/Gone", nil)
	require.NoError(t, err)
	require.NoError(t, fs.DestroyDirAndContent(gone, fs.EnsureErased))
	taken, err := vfs.NewFileDoc("Plan.docs-note", projects.ID(), 0, nil, "text/plain", "text", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	fd, err := fs.CreateFile(taken, nil)
	require.NoError(t, err)
	require.NoError(t, fd.Close())
	before := creationTime(t).Add(-time.Minute)
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", before), ensureAt(inst, "other", "Other.docs-note", before))))

	require.NoError(t, deliver(batchOf(creationOf(inst, "doc", projects.ID()), creationOf(inst, "other", gone.ID()))))
	require.Equal(t, "/Projects/Plan (2).docs-note", pathOf(t, inst, livePointer(t, inst, "doc")))
	require.Equal(t, "/Docs/Other.docs-note", pathOf(t, inst, livePointer(t, inst, "other")))
	require.Len(t, createdEvents(t, inst), 2)
}

// A pointer with the personal ID in a drive (its folder became one, or it is
// the root of a drive of one file) is not in the personal space: a creation
// leaves it, as before.
func TestACreationLeavesAPointerOfThePersonalIDInADrive(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	_, root := ownedDrive(t, inst)
	projects, err := vfs.Mkdir(fs, "/Projects", nil)
	require.NoError(t, err)
	before := creationTime(t).Add(-time.Minute)
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", before))))
	// Its folder entered the drive.
	file := livePointer(t, inst, "doc")
	docs, err := fs.DirByID(file.DirID)
	require.NoError(t, err)
	rootID := root.ID()
	_, err = vfs.ModifyDirMetadata(fs, docs, &vfs.DocPatch{DirID: &rootID})
	require.NoError(t, err)
	rev := storedFile(t, inst, file.ID()).Rev()

	require.NoError(t, deliver(batchOf(creationOf(inst, "doc", projects.ID()))))
	require.Equal(t, rev, storedFile(t, inst, file.ID()).Rev())
	require.Empty(t, createdEvents(t, inst))
}

// A drop left by a delivery that stopped before the pointer of the drive,
// when the drive refuses Erin since: the next delivery takes her untouched
// pointer over, and keeps it.
func TestADropLeftBeforeTheDriveKeepsThePointerTakenOver(t *testing.T) {
	owner, s, root, home := erinsDrive(t)
	require.NoError(t, deliver(batchOf(ensureAt(home, "doc", "Plan.docs-note", creationTime(t).Add(-time.Minute)))))
	made := livePointer(t, home, "doc")
	require.NoError(t, updateRecord(owner, docsMime, "doc", map[string]interface{}{"drop": home.Domain}))
	s.Members[len(s.Members)-1].ReadOnly = true
	require.NoError(t, couchdb.UpdateDoc(owner, s))

	require.NoError(t, deliver(erinCreates(owner, root, home)))
	require.Empty(t, pointersOf(t, owner, "doc"))
	require.Equal(t, made.ID(), livePointer(t, home, "doc").ID())
	events := createdEvents(t, home)
	require.Len(t, events, 1)
	require.Equal(t, made.ID(), events[0].Data.ID)
}

// The drop touches only the instance of the member: not a fallback of
// another person, nor a blocked instance.
func TestADropOnlyRemovesThePointerOfTheMember(t *testing.T) {
	owner, _, root, home := erinsDrive(t)
	other := testutils.NewSetup(t, t.Name()+"other").GetTestInstance()
	installPointerApp(t, other, "docsng", docsMime)
	before := creationTime(t).Add(-time.Minute)
	require.NoError(t, deliver(batchOf(ensureAt(other, "doc", "Plan.docs-note", before))))
	wrong := batchOf(memberCreationOf(owner, "doc", root.ID(), home.Domain, other))
	require.NoError(t, deliver(wrong))
	require.Equal(t, root.ID(), livePointer(t, owner, "doc").DirID)
	require.Len(t, pointersOf(t, other, "doc"), 1, "not the instance of the member")

	require.NoError(t, deliver(batchOf(ensureAt(home, "blocked", "Plan.docs-note", before))))
	home.Blocked = true
	require.NoError(t, instance.Update(home))
	require.NoError(t, deliver(batchOf(memberCreationOf(owner, "blocked", root.ID(), home.Domain, home))))
	require.Len(t, pointersOf(t, home, "blocked"), 1, "a blocked instance is not written")
	require.Equal(t, root.ID(), livePointer(t, owner, "blocked").DirID, "the drive gets its pointer all the same")
}

// A pointer without cozyMetadata is not one the stack made.
func TestAPointerWithoutCozyMetadataIsNotUntouched(t *testing.T) {
	inst := pointerInstance(t)
	untouched, err := untouchedPointer(inst, &vfs.FileDoc{})
	require.NoError(t, err)
	require.False(t, untouched)
}

// The job of the event is lost after the record: the next delivery tells it.
func TestATakenOverPointerIsToldAgainAfterALostJob(t *testing.T) {
	inst := pointerInstance(t)
	projects, err := vfs.Mkdir(inst.VFS(), "/Projects", nil)
	require.NoError(t, err)
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", creationTime(t).Add(-time.Minute)))))
	body := batchOf(creationOf(inst, "doc", projects.ID()))
	lost := errors.New("stopped before the job")
	orig := pushJob
	t.Cleanup(func() { pushJob = orig })
	pushJob = func(*instance.Instance, *job.JobRequest) (*job.Job, error) { return nil, lost }
	require.ErrorIs(t, deliver(body), lost)
	pushJob = orig
	require.Equal(t, "/Projects/Plan.docs-note", pathOf(t, inst, livePointer(t, inst, "doc")))

	require.NoError(t, deliver(body))
	events := createdEvents(t, inst)
	require.Len(t, events, 1)
	require.Equal(t, projects.ID(), publishedData(t, inst, events[0])["dir_id"])
}

// A pointer a person renamed, moved or trashed is hers: the creation leaves
// it, and makes no other.
func TestACreationLeavesAPointerAPersonTouched(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	projects, err := vfs.Mkdir(fs, "/Projects", nil)
	require.NoError(t, err)
	elsewhere, err := vfs.Mkdir(fs, "/Elsewhere", nil)
	require.NoError(t, err)
	before := creationTime(t).Add(-time.Minute)
	require.NoError(t, deliver(batchOf(ensureAt(inst, "renamed", "Plan.docs-note", before),
		ensureAt(inst, "moved", "Moved.docs-note", before), ensureAt(inst, "trashed", "Trashed.docs-note", before))))
	renamedByThePerson(t, inst, livePointer(t, inst, "renamed"), "Mine.docs-note", time.Now())
	moved := livePointer(t, inst, "moved")
	moved.CozyMetadata.UpdatedAt = time.Now()
	elsewhereID := elsewhere.ID()
	_, err = vfs.ModifyFileMetadata(fs, moved, &vfs.DocPatch{DirID: &elsewhereID})
	require.NoError(t, err)
	_, err = vfs.TrashFile(fs, livePointer(t, inst, "trashed"))
	require.NoError(t, err)
	revs := map[string]string{}
	for _, doc := range []string{"renamed", "moved", "trashed"} {
		file := storedFile(t, inst, personalID(docsMime, doc))
		revs[file.ID()] = file.Rev()
	}

	require.NoError(t, deliver(batchOf(creationOf(inst, "renamed", projects.ID()),
		creationOf(inst, "moved", projects.ID()), creationOf(inst, "trashed", projects.ID()))))
	for id, rev := range revs {
		require.Equal(t, rev, storedFile(t, inst, id).Rev())
	}
	require.Len(t, pointersOf(t, inst, "renamed"), 1)
	require.Len(t, pointersOf(t, inst, "moved"), 1)
	require.Empty(t, pointersOf(t, inst, "trashed"))
	require.Empty(t, createdEvents(t, inst))
}

func erinsDrive(t *testing.T) (*instance.Instance, *sharing.Sharing, *vfs.DirDoc, *instance.Instance) {
	t.Helper()
	owner := pointerInstance(t)
	s, root := ownedDrive(t, owner)
	home := testutils.NewSetup(t, t.Name()+"home").GetTestInstance()
	installPointerApp(t, home, "docsng", docsMime)
	s.Members = append(s.Members, sharing.Member{Status: sharing.MemberStatusReady, Instance: home.PageURL("", nil), Email: "erin@example.com"})
	require.NoError(t, couchdb.UpdateDoc(owner, s))
	return owner, s, root, home
}

// erinCreates is the creation by Erin in the drive, her instance as fallback.
func erinCreates(owner *instance.Instance, root *vfs.DirDoc, home *instance.Instance) []byte {
	return batchOf(memberCreationOf(owner, "doc", root.ID(), home.Domain, home))
}

// A member creates in the drive of another, after an ensure on her own
// instance: the pointer goes to the drive, then the untouched one of /Docs
// goes away. A stop between the two loses nothing: both are there, and the
// next delivery ends it.
func TestAMemberCreationInADriveDropsHerUntouchedPointer(t *testing.T) {
	owner, s, root, home := erinsDrive(t)
	require.NoError(t, deliver(batchOf(ensureAt(home, "doc", "Plan.docs-note", creationTime(t).Add(-time.Minute)))))
	require.Equal(t, "/Docs/Plan.docs-note", pathOf(t, home, livePointer(t, home, "doc")))

	body := erinCreates(owner, root, home)
	lost := errors.New("stopped before the job")
	orig := pushJob
	t.Cleanup(func() { pushJob = orig })
	pushJob = func(*instance.Instance, *job.JobRequest) (*job.Job, error) { return nil, lost }
	require.ErrorIs(t, deliver(body), lost)
	pushJob = orig
	require.Equal(t, root.ID(), livePointer(t, owner, "doc").DirID)
	require.Len(t, pointersOf(t, home, "doc"), 1, "kept until the pointer of the drive is there")

	require.NoError(t, deliver(body))
	inDrive := livePointer(t, owner, "doc")
	require.Equal(t, root.ID(), inDrive.DirID)
	require.Empty(t, pointersOf(t, home, "doc"))
	events := createdEvents(t, owner)
	require.Len(t, events, 1)
	require.Equal(t, s.SID, publishedData(t, owner, events[0])["drive_id"])
	require.Empty(t, createdEvents(t, home))
	require.Empty(t, otherEvents(t, owner))
	require.Empty(t, otherEvents(t, home))

	// Sent: a redelivery changes nothing.
	require.NoError(t, sentPending(owner, inDrive.ID()))
	require.NoError(t, deliver(body))
	require.Equal(t, inDrive.Rev(), livePointer(t, owner, "doc").Rev())
	require.Empty(t, pointersOf(t, home, "doc"))
	require.Len(t, createdEvents(t, owner), 1)
}

// Renamed by Erin after a stop, before the drop: it stays.
func TestADropAfterAStopLeavesThePointerSheRenamedMeanwhile(t *testing.T) {
	owner, _, root, home := erinsDrive(t)
	require.NoError(t, deliver(batchOf(ensureAt(home, "doc", "Plan.docs-note", creationTime(t).Add(-time.Minute)))))
	body := erinCreates(owner, root, home)
	lost := errors.New("stopped before the job")
	orig := pushJob
	t.Cleanup(func() { pushJob = orig })
	pushJob = func(*instance.Instance, *job.JobRequest) (*job.Job, error) { return nil, lost }
	require.ErrorIs(t, deliver(body), lost)
	pushJob = orig
	renamedByThePerson(t, home, livePointer(t, home, "doc"), "Mine.docs-note", time.Now())

	require.NoError(t, deliver(body))
	require.Equal(t, "/Docs/Mine.docs-note", pathOf(t, home, livePointer(t, home, "doc")))
	require.Equal(t, root.ID(), livePointer(t, owner, "doc").DirID)
	var marker couchdb.JSONDoc
	require.NoError(t, couchdb.GetDoc(owner, consts.PointerSyncs, creationID(docsMime, "doc"), &marker))
	require.Nil(t, marker.M["drop"], "the drop is done with")
}

// Renamed by Erin since, her pointer is hers: it stays, and nothing goes to
// the drive.
func TestAMemberCreationLeavesThePointerSheRenamed(t *testing.T) {
	owner, _, root, home := erinsDrive(t)
	require.NoError(t, deliver(batchOf(ensureAt(home, "doc", "Plan.docs-note", creationTime(t).Add(-time.Minute)))))
	renamedByThePerson(t, home, livePointer(t, home, "doc"), "Mine.docs-note", time.Now())

	require.NoError(t, deliver(erinCreates(owner, root, home)))
	require.Equal(t, "/Docs/Mine.docs-note", pathOf(t, home, livePointer(t, home, "doc")))
	require.Empty(t, pointersOf(t, owner, "doc"))
	require.Empty(t, createdEvents(t, owner))
	require.Empty(t, createdEvents(t, home))
}

// The owner creates in her own drive after an ensure: the same, on one
// instance.
func TestACreationInAnOwnedDriveDropsTheUntouchedPersonalPointer(t *testing.T) {
	inst := pointerInstance(t)
	s, root := ownedDrive(t, inst)
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", creationTime(t).Add(-time.Minute)))))

	require.NoError(t, deliver(batchOf(creationOf(inst, "doc", root.ID()))))
	require.Equal(t, root.ID(), livePointer(t, inst, "doc").DirID)
	events := createdEvents(t, inst)
	require.Len(t, events, 1)
	require.Equal(t, s.SID, publishedData(t, inst, events[0])["drive_id"])
}

// A member the drive refuses: her untouched pointer is already in the folder
// of the app on her instance, where the creation would go. It is told there.
func TestARefusedMemberCreationTellsHerUntouchedPointer(t *testing.T) {
	owner, s, root, home := erinsDrive(t)
	s.Members[len(s.Members)-1].ReadOnly = true
	require.NoError(t, couchdb.UpdateDoc(owner, s))
	require.NoError(t, deliver(batchOf(ensureAt(home, "doc", "Plan.docs-note", creationTime(t).Add(-time.Minute)))))
	made := livePointer(t, home, "doc")

	require.NoError(t, deliver(erinCreates(owner, root, home)))
	require.Empty(t, pointersOf(t, owner, "doc"))
	require.Equal(t, made.ID(), livePointer(t, home, "doc").ID())
	events := createdEvents(t, home)
	require.Len(t, events, 1)
	require.Equal(t, "proof-of-doc", events[0].Data.CreationProof)
}
