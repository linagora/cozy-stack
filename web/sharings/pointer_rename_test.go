package sharings_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

func TestSharedDrivePointerRenameEvent(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}

	env := setupSharedDrivesEnv(t)
	eA, eB, _ := env.createClients(t)
	const mime = "application/vnd.twake.docs"
	identity := vfs.Pointer{ExternalID: "shared-doc", Role: "editor"}
	createPointer := func(dir, name string, p *vfs.Pointer) *vfs.FileDoc {
		t.Helper()
		id := createFileWithMime(t, eA, dir, name, env.acmeToken, mime)
		doc, err := env.acme.VFS().FileByID(id)
		require.NoError(t, err)
		require.Equal(t, mime, doc.Mime)
		doc.Pointer = p
		require.NoError(t, couchdb.UpdateDoc(env.acme, doc))
		return doc
	}
	original := createPointer(env.productDirID, "Before.docs-note", &identity)
	fileID := original.ID()

	route := "/sharings/drives/" + env.firstSharingID
	w := captureWriter{t: t, client: eB, token: desktopToken(t, env.betty), files: route}
	patchName := func(id, name string) {
		t.Helper()
		w.patch(id, fmt.Sprintf(`{"name": %q}`, name))
	}
	checkSaved := func(name string) *vfs.FileDoc {
		t.Helper()
		saved, err := env.acme.VFS().FileByID(fileID)
		require.NoError(t, err)
		require.Equal(t, name, saved.DocName)
		require.Equal(t, mime, saved.Mime)
		require.Equal(t, &identity, saved.Pointer)
		require.NotEqual(t, original.Rev(), saved.Rev())
		return saved
	}
	readJobs := func() []*job.Job {
		t.Helper()
		jobs, err := job.GetAllJobs(env.acme)
		require.NoError(t, err)
		var events []*job.Job
		for _, j := range jobs {
			if j.WorkerType == "pointer-events" {
				events = append(events, j)
			}
		}
		return events
	}
	checkEvent := func(saved *vfs.FileDoc, wantBy, wantAuthor string) {
		t.Helper()
		var found int
		for _, j := range readJobs() {
			var event struct {
				ID   string `json:"id"`
				Type string `json:"type"`
				Data struct {
					ID        string            `json:"id"`
					DirID     string            `json:"dir_id"`
					Name      string            `json:"name"`
					Mime      string            `json:"mime"`
					Metadata  map[string]string `json:"metadata"`
					By        string            `json:"by"`
					Author    json.RawMessage   `json:"author"`
					Actor     json.RawMessage   `json:"actor"`
					UpdatedAt time.Time         `json:"updated_at"`
				} `json:"data"`
			}
			require.NoError(t, json.Unmarshal(j.Message, &event))
			if event.Data.Name != saved.DocName {
				continue
			}
			found++
			require.Equal(t, "com.twake.drive.file.updated.v1", event.Type)
			require.NotEmpty(t, event.ID)
			require.Equal(t, saved.ID(), event.Data.ID)
			require.Equal(t, saved.DirID, event.Data.DirID)
			require.Equal(t, mime, event.Data.Mime)
			require.Equal(t, map[string]string{"externalId": "shared-doc", "externalRole": "editor"}, event.Data.Metadata)
			require.Equal(t, wantBy, event.Data.By, "attribution for saved rename %q", saved.DocName)
			require.NotNil(t, saved.CozyMetadata)
			require.NotZero(t, saved.CozyMetadata.UpdatedAt)
			require.True(t, saved.CozyMetadata.UpdatedAt.Equal(event.Data.UpdatedAt))
			require.Empty(t, event.Data.Actor)
			if wantAuthor == "" {
				require.Empty(t, event.Data.Author)
			} else {
				require.JSONEq(t, wantAuthor, string(event.Data.Author))
			}
		}
		require.Equal(t, 1, found, "the rename must enqueue exactly one event on the owner")
	}

	events := testutils.CaptureEvents(env.acme)
	patchName(fileID, "Disabled.docs-note")
	checkSaved("Disabled.docs-note")
	require.Empty(t, events(t), "no rename capture by default")
	require.Empty(t, readJobs(), "no rename job by default")

	const flag = "drive.pointer_rename_events.enabled"
	// The HTTP owner server and the same-stack proxy load the instance differently.
	env.acme.FeatureFlags = map[string]interface{}{flag: true}
	owner, err := instance.Get(env.acme.Domain)
	require.NoError(t, err)
	owner.FeatureFlags = env.acme.FeatureFlags
	require.NoError(t, instance.Update(owner))

	// The HTTP proxy forwards only the drive credential; it identifies no actor.
	patchName(fileID, "Through HTTP.docs-note")
	checkEvent(checkSaved("Through HTTP.docs-note"), "other", "")

	code, err := env.betty.CreateShareCode("link", "")
	require.NoError(t, err)
	perms := permission.Set{{Type: consts.Files, Verbs: permission.ALL}}
	_, err = permission.CreateShareSet(env.betty, nil, consts.Apps+"/drive",
		map[string]string{"link": code}, nil, permission.Permission{Permissions: perms}, nil, true)
	require.NoError(t, err)
	visitor := w
	visitor.token = code
	visitor.patch(fileID, `{"name":"Through a link over HTTP.docs-note"}`)
	checkEvent(checkSaved("Through a link over HTTP.docs-note"), "other", "")

	// Select the local shortcut so the original person's token is attributable.
	bettySharing, err := sharing.FindSharing(env.betty, env.firstSharingID)
	require.NoError(t, err)
	bettySharing.Members[0].Instance = "http://" + env.acme.Domain
	require.NoError(t, couchdb.UpdateDoc(env.betty, bettySharing))

	patchName(fileID, "Through local proxy.docs-note")
	checkEvent(checkSaved("Through local proxy.docs-note"), "member",
		fmt.Sprintf(`{"instance":%q,"email":"betty@example.net"}`, strings.TrimPrefix(env.tsB.URL, "http://")))

	visitor.patch(fileID, `{"name":"Through a local link.docs-note"}`)
	checkEvent(checkSaved("Through a local link.docs-note"), "other", "")

	otherCode, _ := driveProxyOtherMemberCodes(t, env)
	other := w
	other.token = otherCode
	other.patch(fileID, `{"name":"Through another member.docs-note"}`)
	checkEvent(checkSaved("Through another member.docs-note"), "other", "")

	patchName(fileID, "Through another member.docs-note")
	patchName(env.checklistID, "Renamed checklist.txt")
	w.patch(fileID, fmt.Sprintf(`{"name":"Moved.docs-note","dir_id":%q}`, env.meetingsDirID))
	saved := checkSaved("Moved.docs-note")
	require.Equal(t, env.meetingsDirID, saved.DirID)
	// A pointer keeps its type whatever its name: renamed to .txt, it still
	// opens in Docs, so its rename is told like the others.
	patchName(fileID, "Changed type.txt")
	checkEvent(checkSaved("Changed type.txt"), "member",
		fmt.Sprintf(`{"instance":%q,"email":"betty@example.net"}`, strings.TrimPrefix(env.tsB.URL, "http://")))

	outside := createPointer(env.outsideOfShareID, "Private.docs-note", &vfs.Pointer{ExternalID: "private-doc"})
	ownerWriter := captureWriter{t: t, client: eA, token: desktopToken(t, env.acme), files: route}
	ownerWriter.patch(outside.ID(), `{"name":"Still private.docs-note"}`)
	private, err := env.acme.VFS().FileByID(outside.ID())
	require.NoError(t, err)
	require.Equal(t, "Still private.docs-note", private.DocName)
	require.Len(t, readJobs(), 6, "no job for an unchanged name, ordinary file, folder move or private file")
}
