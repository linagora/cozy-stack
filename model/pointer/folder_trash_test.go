package pointer

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/stretchr/testify/require"
)

// A folder trashed, then restored, tells each pointer under it as if it had
// been trashed, then restored, alone, dated by the gesture on the folder.
func TestAFolderTrashedTellsItsPointers(t *testing.T) {
	inst := pointerInstance(t)
	withDocsSender(t)
	fs := inst.VFS()
	plans, err := vfs.Mkdir(fs, "/Plans", nil)
	require.NoError(t, err)
	sub, err := vfs.Mkdir(fs, "/Plans/Sub", nil)
	require.NoError(t, err)
	inPlans := pointerFile(t, inst, plans.ID(), "Plan.docs-note", "plan-doc")
	inSub := pointerFile(t, inst, sub.ID(), "Sub.docs-note", "sub-doc")
	pendingCopy(t, inst, plans.ID(), "Copy.docs-note", "plan-doc")
	pointerFile(t, inst, consts.RootDirID, "Out.docs-note", "out-doc")
	owner := capture.Origin{Actor: capture.Actor{Owner: true}}
	done := map[string]bool{}
	gesture := func(action capture.Action, dir *vfs.DirDoc, at time.Time) {
		e := capture.Event{Action: action, Item: capture.DirItem(dir), Origin: owner, Time: at}
		require.True(t, wantsEvent(e))
		consumeEvent(inst, e)
	}

	trashed, err := vfs.TrashDir(fs, plans)
	require.NoError(t, err)
	// The event of a gesture is dated after its write.
	at := time.Now().UTC()
	gesture(capture.Trashed, trashed, at)
	events := runFolderMoves(t, inst, done, at)
	require.Len(t, events, 2, "the two pointers under the folder, not the copy nor the one out of it")
	for _, id := range []string{inPlans.ID(), inSub.ID()} {
		require.Len(t, events[id], 1)
		data := events[id][0].Data.(fileData)
		require.Equal(t, rabbitmq.RoutingKeyDriveFileTrashed, events[id][0].Type)
		require.Equal(t, at, data.UpdatedAt, "dated by the trash of the folder")
		require.Equal(t, byOwner, data.By)
	}

	restored, err := vfs.RestoreDir(fs, trashed)
	require.NoError(t, err)
	gesture(capture.Restored, restored, at.Add(time.Minute))
	events = runFolderMoves(t, inst, done, at.Add(time.Minute))
	require.Len(t, events, 2)
	require.Equal(t, rabbitmq.RoutingKeyDriveFileRestored, events[inSub.ID()][0].Type)

	// Without a side service of pointers, nothing is read.
	conf := config.GetConfig()
	senders := conf.PointerSenders
	conf.PointerSenders = nil
	defer func() { conf.PointerSenders = senders }()
	require.False(t, wantsEvent(capture.Event{Action: capture.Trashed, Item: capture.DirItem(restored), Origin: owner}))
}

// A trashes a folder, restores it, then B trashes it, before the jobs run:
// the trash of each pointer is told once, as B's. The job of A's trash finds
// the folder trashed after it.
func TestALateFolderTrashJobTellsNoLaterTrash(t *testing.T) {
	inst := pointerInstance(t)
	withDocsSender(t)
	fs := inst.VFS()
	plans, err := vfs.Mkdir(fs, "/Plans", nil)
	require.NoError(t, err)
	inPlans := pointerFile(t, inst, plans.ID(), "Plan.docs-note", "plan-doc")
	a := capture.Origin{Actor: capture.Actor{Owner: true}}
	b := capture.Origin{Actor: capture.Actor{Domain: "bob.example.net", Email: "bob@example.net"}}
	// The workers of the stack run the jobs as soon as they are pushed: the
	// gestures are dated when they happen, and pushed once B has trashed the
	// folder, so that no job runs before.
	var gestures []capture.Event
	gesture := func(action capture.Action, dir *vfs.DirDoc, origin capture.Origin) time.Time {
		at := time.Now().UTC()
		gestures = append(gestures, capture.Event{Action: action, Item: capture.DirItem(dir), Origin: origin, Time: at})
		return at
	}
	// As the trash route does, the date of the trash written before it.
	trash := func(dir *vfs.DirDoc) *vfs.DirDoc {
		now := time.Now()
		if dir.CozyMetadata == nil {
			dir.CozyMetadata = vfs.NewCozyMetadata(inst.PageURL("/", nil))
		}
		dir.CozyMetadata.TrashedAt = &now
		trashed, err := vfs.TrashDir(fs, dir)
		require.NoError(t, err)
		return trashed
	}

	trashed := trash(plans)
	gesture(capture.Trashed, trashed, a)
	restored, err := vfs.RestoreDir(fs, trashed)
	require.NoError(t, err)
	gesture(capture.Restored, restored, a)
	time.Sleep(10 * time.Millisecond)
	again := trash(restored)
	byB := gesture(capture.Trashed, again, b)
	require.True(t, storedFile(t, inst, inPlans.ID()).Trashed)
	for _, e := range gestures {
		consumeEvent(inst, e)
	}

	var trashes []time.Time
	for _, e := range runFolderMoves(t, inst, map[string]bool{}, time.Time{})[inPlans.ID()] {
		if e.Type == rabbitmq.RoutingKeyDriveFileTrashed {
			trashes = append(trashes, e.Data.(fileData).UpdatedAt)
		}
	}
	require.Equal(t, []time.Time{byB}, trashes, "the trash of B only, never A's")
}
