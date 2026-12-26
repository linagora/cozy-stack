package pointer

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/stretchr/testify/require"
)

// moveMessage is the event the job of a move publishes, or nil.
func moveMessage(t *testing.T, inst *instance.Instance, e capture.Event) *eventMessage {
	t.Helper()
	msg, err := newEventMessage(e)
	require.NoError(t, err)
	raw, err := job.NewMessage(msg)
	require.NoError(t, err)
	ctx, cancel := job.NewTaskContext(WorkerEvents+"/0", &job.Job{JobID: "job", Domain: inst.Domain, Message: raw}, inst)
	defer cancel()
	pub := &fakePublisher{}
	ctx.Publisher = pub
	require.NoError(t, workEvent(ctx))
	if len(pub.requests) == 0 {
		return nil
	}
	require.Len(t, pub.requests, 1)
	event := pub.requests[0].Payload.(rabbitmq.CloudEvent)
	return &eventMessage{ID: event.ID, Type: event.Type, Data: event.Data.(fileData)}
}

// The whole event of a pointer moved into a drive, as the side service reads
// it at 88c8e78 (drive-events.ts: the file schema with from, and the handler
// of file.moved, which compares from.drive_id with drive_id).
func TestAMoveEventAsTheSideServiceReadsIt(t *testing.T) {
	inst := pointerInstance(t)
	inst.OIDCID = "alice-sub"
	s, root := ownedDrive(t, inst)
	plans, err := vfs.Mkdir(inst.VFS(), "/Plans", nil)
	require.NoError(t, err)
	at := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	identity := &vfs.Pointer{ExternalID: "doc", Role: "owner"}
	before := capture.Item{ID: "file-id", Type: consts.FileType, Name: "Plan.docs-note", DirID: plans.ID(), Mime: docsMime, Pointer: identity}
	after := before
	// The move route keeps the cozyMetadata of the file: the event takes the
	// time of the move.
	after.DirID, after.UpdatedAt = root.ID(), at.Add(-time.Hour)
	e := capture.Event{Action: capture.Moved, Item: after, Before: &before, Time: at, Origin: capture.Origin{Actor: capture.Actor{Owner: true}}}
	require.True(t, wantsEvent(e))

	msg := moveMessage(t, inst, e)
	require.NotNil(t, msg)
	raw, err := json.Marshal(eventRequest(inst, "alice@example.com", msg).Payload)
	require.NoError(t, err)
	var event struct {
		Type string         `json:"type"`
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(raw, &event))
	require.Equal(t, "com.twake.drive.file.moved.v1", event.Type)
	require.Equal(t, map[string]any{
		"id":         "file-id",
		"instance":   inst.Domain,
		"dir_id":     root.ID(),
		"name":       "Plan.docs-note",
		"mime":       docsMime,
		"metadata":   map[string]any{"externalId": "doc", "externalRole": "owner"},
		"by":         "owner",
		"actor":      map[string]any{"sub": "alice-sub", "email": "alice@example.com"},
		"drive_id":   s.SID,
		"drive_name": "Team",
		"from":       map[string]any{"id": "file-id", "instance": inst.Domain, "dir_id": plans.ID(), "name": "Plan.docs-note"},
		"updated_at": "2026-12-26T10:00:00Z",
	}, event.Data)

	// Out of the drive: from names the drive left, and no drive is entered.
	e.Item, e.Before = before, &after
	msg = moveMessage(t, inst, e)
	require.Equal(t, s.SID, msg.Data.From.DriveID)
	require.Empty(t, msg.Data.DriveID)

	// Between two personal folders, or inside the drive: nothing changes for
	// the app.
	other := before
	other.DirID = consts.RootDirID
	e.Item, e.Before = other, &before
	require.Nil(t, moveMessage(t, inst, e))
	inside, err := vfs.Mkdir(inst.VFS(), "/Team/Inside", nil)
	require.NoError(t, err)
	deep := after
	deep.DirID = inside.ID()
	e.Item, e.Before = deep, &after
	require.Nil(t, moveMessage(t, inst, e))

	// A copy waiting for its own document is not told.
	e.Item.Pointer = &vfs.Pointer{ExternalID: "doc", CopyOf: "source"}
	require.False(t, wantsEvent(e))

	// The root of a single-file drive takes its drive with it: its move
	// into another drive is not told.
	single := pointerFile(t, inst, plans.ID(), "Single.docs-note", "single")
	fileDrive := &sharing.Sharing{Drive: true, Owner: true, Active: true, Description: "Single",
		Members: []sharing.Member{{Status: sharing.MemberStatusOwner, Instance: inst.PageURL("", nil), Email: "alice@example.com"}},
		Rules:   []sharing.Rule{{Title: "Single", DocType: consts.Files, Values: []string{single.ID()}}}}
	_, err = fileDrive.Create(inst)
	require.NoError(t, err)
	root2 := capture.FileItem(single)
	moved := root2
	moved.DirID = root.ID()
	require.Nil(t, moveMessage(t, inst, capture.Event{Action: capture.Moved, Item: moved, Before: &root2, Origin: e.Origin}))
}

// With nested drives, the closest one counts; a folder in no known place
// tells nothing, as its drive cannot be told.
func TestAMoveTellsTheClosestDrive(t *testing.T) {
	inst := pointerInstance(t)
	outer, root := ownedDrive(t, inst)
	innerRoot, err := vfs.Mkdir(inst.VFS(), "/Team/Inner", nil)
	require.NoError(t, err)
	inner := &sharing.Sharing{Owner: true, Active: true, Drive: true, Description: "Inner",
		Rules:   []sharing.Rule{{DocType: consts.Files, Values: []string{innerRoot.ID()}}},
		Members: []sharing.Member{{Status: sharing.MemberStatusOwner, Instance: inst.PageURL("", nil), Email: "alice@example.com"}}}
	require.NoError(t, couchdb.CreateDoc(inst, inner))
	identity := &vfs.Pointer{ExternalID: "doc", Role: "owner"}
	inOuter := capture.Item{ID: "file-id", Type: consts.FileType, Name: "Plan.docs-note", DirID: root.ID(), Mime: docsMime, Pointer: identity}
	inInner := inOuter
	inInner.DirID = innerRoot.ID()
	e := capture.Event{Action: capture.Moved, Item: inInner, Before: &inOuter, Time: time.Now(), Origin: capture.Origin{Actor: capture.Actor{Owner: true}}}

	msg := moveMessage(t, inst, e)
	require.NotNil(t, msg)
	require.Equal(t, outer.SID, msg.Data.From.DriveID)
	require.Equal(t, inner.SID, msg.Data.DriveID)
	require.Equal(t, "Inner", msg.Data.DriveName)

	e.Item, e.Before = inOuter, &inInner
	msg = moveMessage(t, inst, e)
	require.NotNil(t, msg)
	require.Equal(t, inner.SID, msg.Data.From.DriveID)
	require.Equal(t, outer.SID, msg.Data.DriveID)

	// A folder left or entered that is gone, or in the trash.
	trashed, err := vfs.Mkdir(inst.VFS(), "/Old", nil)
	require.NoError(t, err)
	_, err = vfs.TrashDir(inst.VFS(), trashed)
	require.NoError(t, err)
	for _, dirID := range []string{"missing-dir", trashed.ID()} {
		unknown := inOuter
		unknown.DirID = dirID
		e.Item, e.Before = inOuter, &unknown
		require.Nil(t, moveMessage(t, inst, e), "left %s", dirID)
		e.Item, e.Before = unknown, &inOuter
		require.Nil(t, moveMessage(t, inst, e), "entered %s", dirID)
	}
}
