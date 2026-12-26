package pointer

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/stretchr/testify/require"
)

func withRenameEvents(t *testing.T) {
	t.Helper()
	conf := config.GetConfig()
	events := conf.PointerRenameEvents
	conf.PointerRenameEvents = true
	t.Cleanup(func() { conf.PointerRenameEvents = events })
}

func renameEvents(t *testing.T, inst *instance.Instance) []eventMessage {
	t.Helper()
	jobs, err := job.GetAllJobs(inst)
	require.NoError(t, err)
	var events []eventMessage
	for _, j := range jobs {
		var msg eventMessage
		if j.WorkerType == WorkerEvents && json.Unmarshal(j.Message, &msg) == nil && msg.Type == rabbitmq.RoutingKeyDriveFileUpdated {
			events = append(events, msg)
		}
	}
	return events
}

// The whole event of a rename, as the side service reads it at 88c8e78
// (drive-events.ts: the file schema, and the handler of file.updated, which
// reads from.name when the new name is only the suffix).
func TestARenameEventAsTheSideServiceReadsIt(t *testing.T) {
	inst := pointerInstance(t)
	withRenameEvents(t)
	inst.OIDCID = "alice-sub"
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	identity := &vfs.Pointer{ExternalID: "doc", Role: "editor"}
	e := capture.Event{
		Action: capture.Renamed,
		Item: capture.Item{ID: "file-id", Type: consts.FileType, Name: "Budget.docs-note", DirID: "dir-id",
			Mime: docsMime, Pointer: identity, UpdatedAt: at},
		Before: &capture.Item{ID: "file-id", Type: consts.FileType, Name: "Plan.docs-note", DirID: "dir-id",
			Mime: docsMime, Pointer: identity},
		Origin: capture.Origin{Actor: capture.Actor{Owner: true}},
	}
	require.True(t, wantsEvent(e))
	msg, err := newEventMessage(e)
	require.NoError(t, err)
	raw, err := json.Marshal(eventRequest(inst, "alice@example.com", msg).Payload)
	require.NoError(t, err)
	var event struct {
		Type string         `json:"type"`
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(raw, &event))
	require.Equal(t, "com.twake.drive.file.updated.v1", event.Type)
	require.Equal(t, map[string]any{
		"id":         "file-id",
		"instance":   inst.Domain,
		"dir_id":     "dir-id",
		"name":       "Budget.docs-note",
		"mime":       docsMime,
		"metadata":   map[string]any{"externalId": "doc", "externalRole": "editor"},
		"by":         "owner",
		"actor":      map[string]any{"sub": inst.OIDCID, "email": "alice@example.com"},
		"from":       map[string]any{"id": "file-id", "instance": inst.Domain, "name": "Plan.docs-note"},
		"updated_at": "2026-12-24T10:00:00Z",
	}, event.Data)

	// A copy waiting for its own document is not renamed in the app.
	e.Item.Pointer = &vfs.Pointer{ExternalID: "doc", CopyOf: "source"}
	require.False(t, wantsEvent(e))
}

func fileEnsure(inst *instance.Instance, doc, fileID, name string, asOf time.Time) string {
	return commandOf(inst, OpEnsure, doc, asOf, fmt.Sprintf(`,"fileId":%q,"name":%q,"role":"editor","onlyIfExists":true`, fileID, name))
}

// When the app refuses a rename made in Drive, its side service sends the
// title back to the file that was renamed (an ensure with fileId and
// onlyIfExists). Only the file that holds the identity of the document is
// changed, wherever it is.
func TestAnEnsureOfTheFileThatHoldsTheDocument(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	_, root := ownedDrive(t, inst)
	// After the files made below, as the side service reads them.
	t0 := time.Now().Add(time.Second).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", t0))))
	personal := livePointer(t, inst, "doc")
	inDrive := pointerFile(t, inst, root.ID(), "In the drive.docs-note", "doc")
	other := pointerFile(t, inst, root.ID(), "Other.docs-note", "other")
	nameOf := func(id string) string {
		t.Helper()
		got, err := fs.FileByID(id)
		require.NoError(t, err)
		return got.DocName
	}

	// The personal pointer gets the title back; the one in the drive is untouched.
	_, err := vfs.ModifyFileMetadata(fs, personal, &vfs.DocPatch{Name: ptr("Renamed.docs-note")})
	require.NoError(t, err)
	require.NoError(t, deliver(batchOf(fileEnsure(inst, "doc", personal.ID(), "Personal title.docs-note", t0.Add(time.Second)))))
	require.Equal(t, "Personal title.docs-note", nameOf(personal.ID()))
	require.Equal(t, "In the drive.docs-note", nameOf(inDrive.ID()), "only the named file")

	// The pointer in a drive the instance owns; the personal one is untouched.
	require.NoError(t, deliver(batchOf(fileEnsure(inst, "doc", inDrive.ID(), "Drive title.docs-note", t0.Add(2*time.Second)))))
	require.Equal(t, "Drive title.docs-note", nameOf(inDrive.ID()))
	require.Equal(t, "Personal title.docs-note", nameOf(personal.ID()), "only the named file")

	// An older command changes nothing.
	require.NoError(t, deliver(batchOf(fileEnsure(inst, "doc", personal.ID(), "Older.docs-note", t0))))
	require.Equal(t, "Personal title.docs-note", nameOf(personal.ID()))

	// A rename made in Drive after the command was read wins.
	stored, err := fs.FileByID(personal.ID())
	require.NoError(t, err)
	stored.CozyMetadata.UpdatedAt = t0.Add(4 * time.Second)
	_, err = vfs.ModifyFileMetadata(fs, stored, &vfs.DocPatch{Name: ptr("Newer in Drive.docs-note")})
	require.NoError(t, err)
	require.NoError(t, deliver(batchOf(fileEnsure(inst, "doc", personal.ID(), "Late.docs-note", t0.Add(3*time.Second)))))
	require.Equal(t, "Newer in Drive.docs-note", nameOf(personal.ID()))

	// A file that is gone, in the trash, or no longer a pointer changes nothing.
	require.NoError(t, deliver(batchOf(fileEnsure(inst, "doc", "missing-file", "Gone.docs-note", t0.Add(5*time.Second)))))
	stored, err = fs.FileByID(personal.ID())
	require.NoError(t, err)
	trashed, err := vfs.TrashFile(fs, stored)
	require.NoError(t, err)
	require.NoError(t, deliver(batchOf(fileEnsure(inst, "doc", trashed.ID(), "Trashed.docs-note", t0.Add(6*time.Second)))))
	again, err := fs.FileByID(personal.ID())
	require.NoError(t, err)
	require.Equal(t, trashed.Rev(), again.Rev(), "the trashed file is not written")
	plain := pointerFile(t, inst, consts.RootDirID, "Plain.docs-note", "doc")
	plain.SetNewPointer(vfs.Pointer{})
	_, err = vfs.ModifyFileMetadata(fs, plain, &vfs.DocPatch{})
	require.NoError(t, err)
	require.NoError(t, deliver(batchOf(fileEnsure(inst, "doc", plain.ID(), "Not a pointer.docs-note", t0.Add(7*time.Second)))))
	require.Equal(t, "Plain.docs-note", nameOf(plain.ID()))

	// A file of another document, a copy waiting for its own, or another type
	// refuses the command, and keeps its name.
	copied := pointerFile(t, inst, consts.RootDirID, "Copy.docs-note", "doc")
	copied.SetNewPointer(vfs.Pointer{ExternalID: "doc", CopyOf: "source"})
	_, err = vfs.ModifyFileMetadata(fs, copied, &vfs.DocPatch{})
	require.NoError(t, err)
	for _, f := range []*vfs.FileDoc{other, copied} {
		err := deliver(batchOf(fileEnsure(inst, "doc", f.ID(), "Refused.docs-note", t0.Add(8*time.Second))))
		require.ErrorIs(t, err, rabbitmq.ErrMalformed)
		require.NotEqual(t, "Refused.docs-note", nameOf(f.ID()))
	}

	// The form stays narrow: no trashed, no scope.
	for _, fields := range []string{
		`,"fileId":"x","name":"A.docs-note","onlyIfExists":true,"trashed":true`,
		`,"fileId":"x","name":"A.docs-note","onlyIfExists":true,"scope":"drive"`,
	} {
		require.ErrorIs(t, deliver(batchOf(commandOf(inst, OpEnsure, "doc", t0, fields))), rabbitmq.ErrMalformed, fields)
	}

	// Without onlyIfExists, as the side service sends it after a move from
	// another instance: the same command, never a creation.
	require.NoError(t, deliver(batchOf(commandOf(inst, OpEnsure, "doc", t0.Add(9*time.Second),
		fmt.Sprintf(`,"fileId":%q,"name":"Unchecked.docs-note"`, inDrive.ID())))))
	require.Equal(t, "Unchecked.docs-note", nameOf(inDrive.ID()))
	count := len(pointersOf(t, inst, "doc"))
	require.NoError(t, deliver(batchOf(commandOf(inst, OpEnsure, "doc", t0.Add(10*time.Second), `,"fileId":"missing-file","name":"New.docs-note"`))))
	require.Len(t, pointersOf(t, inst, "doc"), count, "no pointer made for a file that is gone")
}

// The ensure of one file keeps the role it holds when the command names none,
// and changes nothing in a file read before the last sync, or in no known
// place.
func TestAnEnsureOfTheFileKeepsItsRules(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	t0 := time.Now().Add(time.Second).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", t0))))
	personal := livePointer(t, inst, "doc")
	stored := func(id string) *vfs.FileDoc {
		t.Helper()
		got, err := fs.FileByID(id)
		require.NoError(t, err)
		return got
	}
	require.Equal(t, "editor", personal.Pointer.Role)

	// No role in the command: the file keeps its own.
	require.NoError(t, deliver(batchOf(commandOf(inst, OpEnsure, "doc", t0.Add(time.Second),
		fmt.Sprintf(`,"fileId":%q,"name":"Titled.docs-note","onlyIfExists":true`, personal.ID())))))
	got := stored(personal.ID())
	require.Equal(t, "Titled.docs-note", got.DocName)
	require.Equal(t, "editor", got.Pointer.Role)

	// A personal file, with a command read before the last sync: nothing.
	require.NoError(t, writeSyncMark(inst, docsMime, t0.Add(3*time.Second)))
	require.NoError(t, deliver(batchOf(fileEnsure(inst, "doc", personal.ID(), "Before the sync.docs-note", t0.Add(2*time.Second)))))
	require.Equal(t, "Titled.docs-note", stored(personal.ID()).DocName)

	// A file whose folder cannot be found is in no known place: nothing.
	orphan := pointerFile(t, inst, consts.RootDirID, "Orphan.docs-note", "orphan")
	orphan.DirID = "no-such-folder"
	require.NoError(t, couchdb.UpdateDoc(inst, orphan))
	require.NoError(t, deliver(batchOf(fileEnsure(inst, "orphan", orphan.ID(), "Placed.docs-note", t0.Add(4*time.Second)))))
	var raw vfs.FileDoc
	require.NoError(t, couchdb.GetDoc(inst, consts.Files, orphan.ID(), &raw))
	require.Equal(t, "Orphan.docs-note", raw.DocName)
}

// Docs renames a document: the stack renames its pointers from the
// consumer, out of any request, so no file.updated goes back to the side
// service, which would apply it again.
func TestARenameByTheAppTellsNothingBack(t *testing.T) {
	inst := pointerInstance(t)
	withRenameEvents(t)
	t0 := time.Now().Add(time.Second).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", t0))))
	file := livePointer(t, inst, "doc")

	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Budget.docs-note", t0.Add(time.Second)))))
	require.Equal(t, "Budget.docs-note", livePointer(t, inst, "doc").DocName)
	require.NoError(t, deliver(batchOf(fileEnsure(inst, "doc", file.ID(), "Roadmap.docs-note", t0.Add(2*time.Second)))))
	got, err := inst.VFS().FileByID(file.ID())
	require.NoError(t, err)
	require.Equal(t, "Roadmap.docs-note", got.DocName)
	require.Empty(t, renameEvents(t, inst))
}
