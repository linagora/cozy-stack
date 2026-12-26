package pointer

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/stretchr/testify/require"
)

// The commands the side service sends at 88c8e78 when Docs refuses a move
// made in Drive (drive-events.ts, file.moved): the pointer back to the folder
// it came from, or that file alone to the trash or removed. The service
// stamps them with the time it sends them.
func moveBackOf(inst *instance.Instance, doc, fileID, name, dirID string, asOf time.Time) string {
	return commandOf(inst, OpEnsure, doc, asOf, fmt.Sprintf(`,"name":%q,"role":"editor","dirId":%q,"fileId":%q`, name, dirID, fileID))
}

func fileGestureOf(inst *instance.Instance, op Operation, doc, fileID string, asOf time.Time) string {
	return commandOf(inst, op, doc, asOf, fmt.Sprintf(`,"fileId":%q`, fileID))
}

func movedIntoDrive(t *testing.T, inst *instance.Instance, file *vfs.FileDoc, dirID string) *vfs.FileDoc {
	t.Helper()
	moved, err := vfs.ModifyFileMetadata(inst.VFS(), file, &vfs.DocPatch{DirID: &dirID})
	require.NoError(t, err)
	return moved
}

func storedFile(t *testing.T, inst *instance.Instance, id string) *vfs.FileDoc {
	t.Helper()
	file, err := inst.VFS().FileByID(id)
	require.NoError(t, err)
	return file
}

func TestAMoveRefusedByTheAppPutsThePointerBack(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	_, root := ownedDrive(t, inst)
	from, err := vfs.Mkdir(fs, "/Plans", nil)
	require.NoError(t, err)
	file := pointerFile(t, inst, from.ID(), "Plan.docs-note", "doc")
	file = movedIntoDrive(t, inst, file, root.ID())
	t0 := time.Now().Add(time.Second).UTC()

	// A file took the name meanwhile: the pointer gets the suffix.
	pointerFile(t, inst, from.ID(), "Plan.docs-note", "other")
	require.NoError(t, deliver(batchOf(moveBackOf(inst, "doc", file.ID(), "Plan.docs-note", from.ID(), t0))))
	back := storedFile(t, inst, file.ID())
	require.Equal(t, from.ID(), back.DirID)
	require.Equal(t, "Plan (2).docs-note", back.DocName)
	require.Equal(t, "doc", back.Pointer.ExternalID)
	jobs, err := job.GetAllJobs(inst)
	require.NoError(t, err)
	for _, j := range jobs {
		var msg eventMessage
		if j.WorkerType == WorkerEvents && json.Unmarshal(j.Message, &msg) == nil {
			require.NotEqual(t, rabbitmq.RoutingKeyDriveFileMoved, msg.Type, "the move back is not told back")
		}
	}

	// Already in that folder: only the title.
	require.NoError(t, deliver(batchOf(moveBackOf(inst, "doc", file.ID(), "Budget.docs-note", from.ID(), t0.Add(time.Second)))))
	require.Equal(t, "Budget.docs-note", storedFile(t, inst, file.ID()).DocName)

	// A folder that is gone, or in the trash, leaves the pointer where it is.
	moved := movedIntoDrive(t, inst, storedFile(t, inst, file.ID()), root.ID())
	t1 := time.Now().Add(time.Second).UTC()
	require.NoError(t, deliver(batchOf(moveBackOf(inst, "doc", file.ID(), "Budget.docs-note", "missing-dir", t1))))
	require.Equal(t, root.ID(), storedFile(t, inst, file.ID()).DirID)
	trashedDir, err := vfs.Mkdir(fs, "/Old", nil)
	require.NoError(t, err)
	_, err = vfs.TrashDir(fs, trashedDir)
	require.NoError(t, err)
	require.NoError(t, deliver(batchOf(moveBackOf(inst, "doc", file.ID(), "Budget.docs-note", trashedDir.ID(), t1.Add(time.Second)))))
	require.Equal(t, moved.Rev(), storedFile(t, inst, file.ID()).Rev())

	// A file of another document refuses the command.
	other := pointerFile(t, inst, root.ID(), "Other.docs-note", "other")
	err = deliver(batchOf(moveBackOf(inst, "doc", other.ID(), "Other.docs-note", from.ID(), t1.Add(2*time.Second))))
	require.ErrorIs(t, err, rabbitmq.ErrMalformed)
	require.Equal(t, root.ID(), storedFile(t, inst, other.ID()).DirID)

	// The form stays narrow: no trashed, no onlyIfExists, no scope.
	for _, fields := range []string{
		`,"fileId":"x","name":"A.docs-note","dirId":"d","trashed":false`,
		`,"fileId":"x","name":"A.docs-note","dirId":"d","onlyIfExists":true`,
		`,"fileId":"x","name":"A.docs-note","dirId":"d","scope":"drive"`,
		`,"fileId":"x","dirId":"d"`,
	} {
		require.ErrorIs(t, deliver(batchOf(commandOf(inst, OpEnsure, "doc", t1, fields))), rabbitmq.ErrMalformed, fields)
	}
}

func TestAMoveRefusedByTheAppTrashesOrRemovesThatFileOnly(t *testing.T) {
	inst := pointerInstance(t)
	_, root := ownedDrive(t, inst)
	t0 := time.Now().Add(time.Second).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", t0))))
	personal := livePointer(t, inst, "doc")
	inDrive := pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc")

	require.NoError(t, deliver(batchOf(fileGestureOf(inst, OpTrash, "doc", inDrive.ID(), t0.Add(time.Second)))))
	trashed := storedFile(t, inst, inDrive.ID())
	require.True(t, trashed.Trashed)
	require.NotEmpty(t, trashed.TrashedFrom, "trashed from the drive, as any trash of the stack")
	require.False(t, storedFile(t, inst, personal.ID()).Trashed, "only the named file")

	again := pointerFile(t, inst, root.ID(), "Again.docs-note", "doc")
	t1 := time.Now().Add(time.Second).UTC()
	require.NoError(t, deliver(batchOf(fileGestureOf(inst, OpRemove, "doc", again.ID(), t1))))
	_, err := inst.VFS().FileByID(again.ID())
	require.ErrorIs(t, err, os.ErrNotExist, "an empty pointer goes")
	require.Equal(t, "doc", storedFile(t, inst, personal.ID()).Pointer.ExternalID, "only the named file")

	// No tombstone: the service brings the people in step right after, and
	// an ensure it read before the remove still gives a pointer.
	require.NoError(t, deliver(batchOf(fileGestureOf(inst, OpRemove, "doc", personal.ID(), t1.Add(time.Second)))))
	_, err = inst.VFS().FileByID(personal.ID())
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", t1))))
	require.False(t, livePointer(t, inst, "doc").Trashed, "made again")
	require.NoError(t, deliver(batchOf(fileGestureOf(inst, OpRemove, "doc", "missing-file", t1.Add(2*time.Second)))))

	// The form stays narrow: no dirId, no onlyIfExists, no scope.
	for _, fields := range []string{
		`,"fileId":"x","dirId":"d"`,
		`,"fileId":"x","scope":"drive"`,
		`,"fileId":"x","onlyIfExists":true`,
	} {
		require.ErrorIs(t, deliver(batchOf(commandOf(inst, OpTrash, "doc", t1, fields))), rabbitmq.ErrMalformed, fields)
	}
}
