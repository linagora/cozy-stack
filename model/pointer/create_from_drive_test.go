package pointer

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

const creationAsOf = "2026-12-23T10:00:00Z"

// creationOf is the ensure the Docs side service sends for a document created
// from a folder of Drive, on the instance of its creator.
func creationOf(inst *instance.Instance, doc, dirID string) string {
	return fmt.Sprintf(`{"op":"ensure","instance":%q,"externalId":%q,"name":"Plan.docs-note","role":"owner","dirId":%q,"proof":"proof-of-%s","asOf":%q}`,
		inst.Domain, doc, dirID, doc, creationAsOf)
}

// memberCreationOf is the ensure for a document created in the shared drive of
// another instance: the member who created it, and her own instance.
func memberCreationOf(owner *instance.Instance, doc, dirID, member string, home *instance.Instance) string {
	return fmt.Sprintf(`{"op":"ensure","instance":%q,"externalId":%q,"name":"Plan.docs-note","dirId":%q,"proof":"proof-of-%s","member":%q,"fallback":{"instance":%q,"folder":"Docs"},"asOf":%q}`,
		owner.Domain, doc, dirID, doc, member, home.Domain, creationAsOf)
}

func createdEvents(t *testing.T, inst *instance.Instance) []eventMessage {
	t.Helper()
	jobs, err := job.GetAllJobs(inst)
	require.NoError(t, err)
	var events []eventMessage
	for _, j := range jobs {
		var msg eventMessage
		if j.WorkerType == WorkerEvents && json.Unmarshal(j.Message, &msg) == nil && msg.Type == rabbitmq.RoutingKeyDriveFileCreated {
			events = append(events, msg)
		}
	}
	return events
}

// publishedData is the data of the event as the side service reads it.
func publishedData(t *testing.T, inst *instance.Instance, msg eventMessage) map[string]any {
	t.Helper()
	raw, err := json.Marshal(eventRequest(inst, "", &msg).Payload)
	require.NoError(t, err)
	var event struct {
		Type string         `json:"type"`
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(raw, &event))
	require.Equal(t, "com.twake.drive.file.created.v1", event.Type)
	return event.Data
}

func pathOf(t *testing.T, inst *instance.Instance, file *vfs.FileDoc) string {
	t.Helper()
	path, err := file.Path(inst.VFS())
	require.NoError(t, err)
	return path
}

func TestCreationFromAPersonalFolder(t *testing.T) {
	inst := pointerInstance(t)
	projects, err := vfs.Mkdir(inst.VFS(), "/Projects", nil)
	require.NoError(t, err)

	body := batchOf(creationOf(inst, "doc", projects.ID()))
	require.NoError(t, deliver(body))
	file := livePointer(t, inst, "doc")
	require.Equal(t, "/Projects/Plan.docs-note", pathOf(t, inst, file))
	events := createdEvents(t, inst)
	require.Len(t, events, 1)

	// What the side service reads: its own write (written_by, no by), the
	// proof to give back to Docs, and the pointer of its type (drive-events.ts).
	data := publishedData(t, inst, events[0])
	require.Equal(t, map[string]any{
		"id":             file.ID(),
		"instance":       inst.Domain,
		"dir_id":         projects.ID(),
		"name":           "Plan.docs-note",
		"mime":           docsMime,
		"metadata":       map[string]any{"externalId": "doc", "externalRole": "owner"},
		"written_by":     "docs-side-service",
		"creation_proof": "proof-of-doc",
		"updated_at":     data["updated_at"],
	}, data)
	_, err = time.Parse(time.RFC3339, data["updated_at"].(string))
	require.NoError(t, err)

	// A redelivery finds the pointer: nothing written. The event is not sent
	// yet (no RabbitMQ here): it is pushed again, with the same ID.
	require.NoError(t, deliver(body))
	require.Equal(t, file.Rev(), livePointer(t, inst, "doc").Rev())
	again := createdEvents(t, inst)
	require.Len(t, again, 2)
	require.Equal(t, again[0].ID, again[1].ID)
}

func TestCreationFromAFolderThatIsGone(t *testing.T) {
	inst := pointerInstance(t)
	gone, err := vfs.Mkdir(inst.VFS(), "/Gone", nil)
	require.NoError(t, err)
	require.NoError(t, inst.VFS().DestroyDirAndContent(gone, inst.VFS().EnsureErased))
	trashed, err := vfs.Mkdir(inst.VFS(), "/Trashed", nil)
	require.NoError(t, err)
	_, err = vfs.TrashDir(inst.VFS(), trashed)
	require.NoError(t, err)

	require.NoError(t, deliver(batchOf(creationOf(inst, "gone", gone.ID()), creationOf(inst, "trashed", trashed.ID()))))
	// The person created a document: she finds it in the folder of the app.
	require.Equal(t, "/Docs/Plan.docs-note", pathOf(t, inst, livePointer(t, inst, "gone")))
	require.Equal(t, "/Docs/Plan (2).docs-note", pathOf(t, inst, livePointer(t, inst, "trashed")))
	require.Len(t, createdEvents(t, inst), 2)
}

func TestCreationFromAnOwnedDrive(t *testing.T) {
	inst := pointerInstance(t)
	s, root := ownedDrive(t, inst)

	body := batchOf(creationOf(inst, "doc", root.ID()))
	require.NoError(t, deliver(body))
	file := livePointer(t, inst, "doc")
	require.Equal(t, root.ID(), file.DirID)
	events := createdEvents(t, inst)
	require.Len(t, events, 1)
	data := publishedData(t, inst, events[0])
	require.Equal(t, map[string]any{
		"id":             file.ID(),
		"instance":       inst.Domain,
		"dir_id":         root.ID(),
		"name":           "Plan.docs-note",
		"mime":           docsMime,
		"metadata":       map[string]any{"externalId": "doc", "externalRole": "owner"},
		"written_by":     "docs-side-service",
		"creation_proof": "proof-of-doc",
		"drive_id":       s.SID,
		"drive_name":     "Team",
		"updated_at":     data["updated_at"],
	}, data)

	// Sent: a redelivery writes and publishes nothing.
	require.NoError(t, sentPending(inst, file.ID()))
	require.NoError(t, deliver(body))
	require.Equal(t, file.Rev(), livePointer(t, inst, "doc").Rev())
	require.Len(t, createdEvents(t, inst), 1)

	// Trashed by a person, it is not created again by a redelivery.
	_, err := vfs.TrashFile(inst.VFS(), file)
	require.NoError(t, err)
	require.NoError(t, deliver(body))
	require.Empty(t, pointersOf(t, inst, "doc"))
	require.Len(t, createdEvents(t, inst), 1)
}

func TestCreationInARevokedDrive(t *testing.T) {
	owner := pointerInstance(t)
	s, root := ownedDrive(t, owner)
	s.Members = append(s.Members, sharing.Member{Status: sharing.MemberStatusReady, Instance: "https://erin.example.net", Email: "erin@example.com"})
	s.Active = false
	require.NoError(t, couchdb.UpdateDoc(owner, s))
	home := testutils.NewSetup(t, t.Name()+"home").GetTestInstance()
	installPointerApp(t, home, "docsng", docsMime)

	require.NoError(t, deliver(batchOf(memberCreationOf(owner, "doc", root.ID(), "erin.example.net", home))))
	require.Empty(t, pointersOf(t, owner, "doc"))
	require.Equal(t, "/Docs/Plan.docs-note", pathOf(t, home, livePointer(t, home, "doc")))

	// A fallback on no instance of this stack refuses the item.
	unknown := strings.Replace(memberCreationOf(owner, "other", root.ID(), "erin.example.net", home), home.Domain, "unknown.cozy.local", 1)
	require.ErrorIs(t, deliver(batchOf(unknown)), rabbitmq.ErrMalformed)
	require.Empty(t, pointersOf(t, owner, "other"))
}

func TestCreationByAMemberOfADrive(t *testing.T) {
	owner := pointerInstance(t)
	s, root := ownedDrive(t, owner)
	s.Members = append(s.Members, sharing.Member{Status: sharing.MemberStatusReady, Instance: "https://Erin.example.net", Email: "erin@example.com"})
	require.NoError(t, couchdb.UpdateDoc(owner, s))
	home := testutils.NewSetup(t, t.Name()+"home").GetTestInstance()
	installPointerApp(t, home, "docsng", docsMime)

	// Erin writes to the drive: the pointer is in it.
	require.NoError(t, deliver(batchOf(memberCreationOf(owner, "erin", root.ID(), "erin.example.net", home))))
	require.Equal(t, root.ID(), livePointer(t, owner, "erin").DirID)
	require.Equal(t, s.SID, publishedData(t, owner, createdEvents(t, owner)[0])["drive_id"])

	// Bob is a ready member who only reads it: the pointer goes to his own instance.
	require.Contains(t, s.Members, sharing.Member{Status: sharing.MemberStatusReady, Instance: "https://bob.example.net", Email: "bob@example.com", ReadOnly: true})
	require.NoError(t, deliver(batchOf(memberCreationOf(owner, "bob", root.ID(), "bob.example.net", home))))
	require.Empty(t, pointersOf(t, owner, "bob"))
	require.Equal(t, "/Docs/Plan.docs-note", pathOf(t, home, livePointer(t, home, "bob")))
	events := createdEvents(t, home)
	require.Len(t, events, 1)
	data := publishedData(t, home, events[0])
	require.Equal(t, home.Domain, data["instance"])
	require.Equal(t, "proof-of-bob", data["creation_proof"])
	require.NotContains(t, data, "drive_id")

	// Without a fallback, a member refused by the drive refuses the item.
	refused := fmt.Sprintf(`{"op":"ensure","instance":%q,"externalId":"carl","name":"Plan.docs-note","dirId":%q,"proof":"p","member":"carl.example.net","asOf":%q}`,
		owner.Domain, root.ID(), creationAsOf)
	require.ErrorIs(t, deliver(batchOf(refused)), rabbitmq.ErrMalformed)
	require.Empty(t, pointersOf(t, owner, "carl"))
}
