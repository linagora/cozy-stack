package middlewares

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/model/vfs/vfsafero"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/pkg/realtime"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

const docsTestMIME = "application/vnd.twake.docs"

func docsCaptureContext(inst *instance.Instance) echo.Context {
	c := echo.New().NewContext(httptest.NewRequest("POST", "/", nil), httptest.NewRecorder())
	SetInstance(c, inst)
	return c
}

func docsFixtureFile(id, dirID string) *vfs.FileDoc {
	return &vfs.FileDoc{Type: consts.FileType, DocID: id, DocName: id, DirID: dirID,
		Mime: docsTestMIME, Pointer: &vfs.Pointer{ExternalID: "docs-" + id, Role: "editor"},
		Metadata: vfs.Metadata{"externalId": "not-the-docs-id", "secret": "private value"},
	}
}

func TestDocsPointerCaptureAttribution(t *testing.T) {
	inst := &instance.Instance{Domain: "alice.example.org", OrgID: "alpha"}
	for _, tc := range []struct {
		name   string
		perm   string
		actor  string
		claims permission.Claims
	}{
		{name: "owner", perm: permission.TypeWebapp, actor: inst.Domain, claims: permission.Claims{SessionID: "session"}},
		{name: "link", perm: permission.TypeShareByLink},
		{name: "transport-only", perm: permission.TypeShareInteract},
		{name: "transport-only-with-named-member"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := docsCaptureContext(inst)
			if tc.perm == "" {
				SetActor(c, &Actor{Domain: "bob.example.org", Person: true, origin: ActorUnknown})
			} else {
				c.Set("claims", tc.claims)
				require.NoError(t, ResolveRequestActor(c, inst, &permission.Permission{Type: tc.perm}))
			}
			capture := NewDocsPointerCapture(c)
			file := docsFixtureFile("pointer", consts.RootDirID)
			file.SetRev("1-insert")
			capture.ObserveCommittedWrite(realtime.EventCreate, file, nil)
			events, complete := capture.Events()
			require.True(t, complete)
			require.Len(t, events, 1)
			require.Equal(t, tc.actor, events[0].TwakeActor)
		})
	}
	require.Nil(t, NewDocsPointerCapture(docsCaptureContext(&instance.Instance{Domain: inst.Domain})))
}

func TestDocsPointerCaptureOrganization(t *testing.T) {
	inst := &instance.Instance{Domain: "alice.example.org", OrgID: "alpha"}
	capture := NewDocsPointerCapture(docsCaptureContext(inst))
	require.NotNil(t, capture)
	inst.OrgID = "beta"

	file := docsFixtureFile("pointer", consts.RootDirID)
	file.SetRev("1-insert")
	capture.ObserveCommittedWrite(realtime.EventCreate, file, nil)
	events, complete := capture.Events()
	require.True(t, complete)
	require.Len(t, events, 1)
	require.Equal(t, "alpha", events[0].TwakeOrg)

	// No brokers are configured: matching organizations reach manager lookup,
	// but mismatched organizations must be rejected before transport.
	service := &rabbitmq.RabbitMQService{}
	require.ErrorIs(t, service.PublishDriveEventToDocs(t.Context(), inst, "beta", events[0]), rabbitmq.ErrDriveEventNotAuthorized)
	original := &instance.Instance{Domain: inst.Domain, OrgID: "alpha"}
	require.ErrorIs(t, service.PublishDriveEventToDocs(t.Context(), original, "alpha", events[0]), rabbitmq.ErrManagerNotFound)
}

func TestDocsPointerCaptureExcludedWrites(t *testing.T) {
	for _, tc := range []struct {
		name, verb string
		set        func(old, next *vfs.FileDoc)
	}{
		{"pending-create", realtime.EventCreate, func(_, next *vfs.FileDoc) { next.Pointer.CopyOf = "source" }},
		{"pending-purge", realtime.EventDelete, func(_, next *vfs.FileDoc) { next.Pointer.CopyOf = "source" }},
		{"pending-rename", realtime.EventUpdate, func(old, next *vfs.FileDoc) {
			old.Pointer.CopyOf, next.Pointer.CopyOf = "source", "source"
		}},
		{"pending-to-settled", realtime.EventUpdate, func(old, _ *vfs.FileDoc) { old.Pointer.CopyOf = "source" }},
		{"settled-to-pending", realtime.EventUpdate, func(_, next *vfs.FileDoc) { next.Pointer.CopyOf = "source" }},
		{"pending-trash", realtime.EventUpdate, func(_, next *vfs.FileDoc) { next.Trashed, next.Pointer.CopyOf = true, "source" }},
		{"pending-restore", realtime.EventUpdate, func(old, _ *vfs.FileDoc) { old.Trashed, old.Pointer.CopyOf = true, "source" }},
		{"mime-change-away", realtime.EventUpdate, func(_, next *vfs.FileDoc) { next.Mime = "text/plain" }},
		{"mime-change-to-docs", realtime.EventUpdate, func(old, _ *vfs.FileDoc) { old.Mime = "text/plain" }},
		{"move-and-rename", realtime.EventUpdate, func(_, next *vfs.FileDoc) { next.DirID = "other" }},
		{"move", realtime.EventUpdate, func(old, next *vfs.FileDoc) { next.DirID, next.DocName = "other", old.DocName }},
		{"identity-change", realtime.EventUpdate, func(_, next *vfs.FileDoc) { next.Pointer.ExternalID = "other" }},
		{"metadata-only", realtime.EventUpdate, func(old, next *vfs.FileDoc) {
			next.DocName = old.DocName
			next.Tags = []string{"tag"}
		}},
		{"content-only", realtime.EventUpdate, func(old, next *vfs.FileDoc) {
			next.DocName = old.DocName
			next.ByteSize = 42
		}},
		{"create-in-trash", realtime.EventCreate, func(_, next *vfs.FileDoc) { next.Trashed = true }},
		{"rename-in-trash", realtime.EventUpdate, func(old, next *vfs.FileDoc) { old.Trashed, next.Trashed = true, true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			capture := NewDocsPointerCapture(docsCaptureContext(&instance.Instance{Domain: "alice.example.org", OrgID: "alpha"}))
			old := docsFixtureFile("pointer", consts.RootDirID)
			old.SetRev("1-insert")
			next := docsFixtureFile(old.ID(), old.DirID)
			next.DocName = "renamed"
			next.SetRev("2-write")
			tc.set(old, next)
			if tc.verb == realtime.EventUpdate {
				capture.ObserveCommittedWrite(tc.verb, next, old)
			} else {
				capture.ObserveCommittedWrite(tc.verb, next, nil)
			}
			events, withinLimit := capture.Events()
			require.True(t, withinLimit)
			require.Empty(t, events)
		})
	}
}

func TestDocsPointerCaptureBound(t *testing.T) {
	capture := NewDocsPointerCapture(docsCaptureContext(&instance.Instance{Domain: "alice.example.org", OrgID: "alpha"}))
	for i := range 1001 {
		file := docsFixtureFile(fmt.Sprintf("file-%d", i), consts.RootDirID)
		file.SetRev("1-created")
		capture.ObserveCommittedWrite(realtime.EventCreate, file, nil)
		if i == 999 {
			events, complete := capture.Events()
			require.True(t, complete)
			require.Len(t, events, 1000)
		}
	}
	events, complete := capture.Events()
	require.False(t, complete)
	require.Empty(t, events)
}

func docsIntegrationCapture(t *testing.T) (*DocsPointerCapture, vfs.Indexer) {
	t.Helper()
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	require.NoError(t, config.LoadTestFile())
	testutils.NeedCouchdb(t)
	inst := &instance.Instance{Domain: "alice.example.org", OrgID: "capture-alpha", ContextName: "twake", Prefix: fmt.Sprintf("docs-capture-%d", time.Now().UnixNano())}
	member := &instance.Instance{Domain: "bob.example.org", OrgID: "capture-alpha"}
	c := docsCaptureContext(member)
	c.Set("claims", permission.Claims{SessionID: "session"})
	require.NoError(t, ResolveRequestActor(c, member, &permission.Permission{Type: permission.TypeWebapp}))
	SetInstance(c, inst)
	capture := NewDocsPointerCapture(c)
	require.NotNil(t, capture)
	index := vfs.NewCouchdbIndexer(capture)
	require.NoError(t, index.InitIndex())
	t.Cleanup(func() { require.NoError(t, couchdb.DeleteDB(inst, consts.Files)) })
	return capture, index
}

func TestDocsPointerCaptureMetadataWrites(t *testing.T) {
	capture, index := docsIntegrationCapture(t)
	require.NoError(t, couchdb.CreateDB(capture.Instance, consts.FilesVersions))
	t.Cleanup(func() { require.NoError(t, couchdb.DeleteDB(capture.Instance, consts.FilesVersions)) })
	root := t.TempDir()
	const segment = "files"
	storage := &url.URL{Scheme: "file", Path: root}
	fs, err := vfsafero.New(capture, index, capture.Instance,
		config.Lock().ReadWrite(capture.Instance, "vfs"), storage, segment)
	require.NoError(t, err)
	require.NoError(t, os.Mkdir(filepath.Join(root, segment), 0o700))

	for _, tc := range []struct {
		name, wantMIME, wantClass string
		pending, ordinary         bool
	}{
		{name: "settled", wantMIME: docsTestMIME, wantClass: "document"},
		{name: "pending", wantMIME: docsTestMIME, wantClass: "document", pending: true},
		{name: "ordinary", wantMIME: "text/plain", wantClass: "text", ordinary: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := docsFixtureFile(tc.name, consts.RootDirID)
			file.Mime, file.Class = docsTestMIME, "document"
			if tc.pending {
				file.Pointer.CopyOf = "source"
			}
			if tc.ordinary {
				file.Pointer = nil
				file.Mime, file.Class = "application/pdf", "pdf"
			} else {
				// An ordinary metadata key is not the protected copy marker.
				file.Metadata["externalCopyOf"] = "app metadata"
			}
			require.NoError(t, os.WriteFile(filepath.Join(root, segment, file.DocName), nil, 0o600))
			prior, withinLimit := capture.Events()
			require.True(t, withinLimit)
			require.NoError(t, couchdb.CreateNamedDoc(capture, file))
			before, withinLimit := capture.Events()
			require.True(t, withinLimit)
			if tc.pending || tc.ordinary {
				require.Equal(t, prior, before)
			} else {
				require.Len(t, before, len(prior)+1)
				created := before[len(prior)]
				require.Equal(t, "com.twake.drive.file.created.v1", created.Type)
				require.Equal(t, file.Rev(), created.Data.(docsPointerData).Revision)
			}
			name := file.DocName + ".txt"
			if !tc.ordinary {
				_, err := vfs.ModifyFileMetadata(fs, file, &vfs.DocPatch{Name: &name})
				require.ErrorIs(t, err, vfs.ErrPointerMimeChange)
				unchanged, err := fs.FileByID(file.ID())
				require.NoError(t, err)
				require.Equal(t, file.DocName, unchanged.DocName)
				require.Equal(t, file.Mime, unchanged.Mime)
				require.Equal(t, file.Rev(), unchanged.Rev())
				_, err = os.Stat(filepath.Join(root, segment, name))
				require.ErrorIs(t, err, os.ErrNotExist)
				after, withinLimit := capture.Events()
				require.True(t, withinLimit)
				require.Equal(t, before, after)
				name = "renamed-" + file.DocName + " v1.2"
			}
			class := "image"
			changed, err := vfs.ModifyFileMetadata(fs, file, &vfs.DocPatch{Name: &name, Class: &class})
			require.NoError(t, err)
			saved, err := fs.FileByID(file.ID())
			require.NoError(t, err)
			require.Equal(t, name, saved.DocName)
			require.Equal(t, tc.wantMIME, saved.Mime)
			require.Equal(t, tc.wantClass, saved.Class)
			require.Equal(t, file.Pointer, saved.Pointer)
			require.Equal(t, changed.Rev(), saved.Rev())
			require.NotEqual(t, file.Rev(), saved.Rev())
			_, err = os.Stat(filepath.Join(root, segment, name))
			require.NoError(t, err)
			require.NoError(t, fs.DestroyFile(saved))
			_, err = os.Stat(filepath.Join(root, segment, name))
			require.ErrorIs(t, err, os.ErrNotExist)
			_, err = fs.FileByID(file.ID())
			require.ErrorIs(t, err, os.ErrNotExist)

			events, withinLimit := capture.Events()
			require.True(t, withinLimit)
			if tc.pending || tc.ordinary {
				require.Equal(t, before, events)
				return
			}
			require.Len(t, events, len(before)+2)
			updated, destroyed := events[len(before)], events[len(before)+1]
			require.Equal(t, "com.twake.drive.file.updated.v1", updated.Type)
			require.Equal(t, changed.Rev(), updated.Data.(docsPointerData).Revision)
			require.Equal(t, name, updated.Data.(docsPointerData).Name)
			require.Equal(t, "com.twake.drive.file.destroyed.v1", destroyed.Type)
			require.Equal(t, saved.Rev(), destroyed.Data.(docsPointerData).Revision)
		})
	}
}

func TestDocsPointerCaptureDelivery(t *testing.T) {
	capture, index := docsIntegrationCapture(t)
	inst := capture.Instance
	// The lower-level write represents a trusted writer; VFS create currently strips identity.
	file := docsFixtureFile("pointer", consts.RootDirID)
	require.NoError(t, couchdb.CreateNamedDoc(capture, file))
	createdRev := file.Rev()
	rename := file.Clone().(*vfs.FileDoc)
	rename.DocName = "alice.txt"
	require.NoError(t, index.UpdateFileDoc(file, rename))
	saved, err := index.FileByID(file.ID())
	require.NoError(t, err)
	require.Equal(t, "alice.txt", saved.DocName)
	require.NotEqual(t, createdRev, saved.Rev())

	// All three negatives commit, but don't belong in the Docs stream.
	forgery := docsFixtureFile("forged", consts.RootDirID)
	require.NoError(t, index.CreateNamedFileDoc(forgery)) // strips the attempted identity
	forged, err := index.FileByID(forgery.ID())
	require.NoError(t, err)
	require.Nil(t, forged.Pointer)
	wrongMIME := docsFixtureFile("wrong-mime", consts.RootDirID)
	wrongMIME.Mime = "text/plain"
	require.NoError(t, couchdb.CreateNamedDoc(capture, wrongMIME))
	command := docsFixtureFile("command", consts.RootDirID)
	require.NoError(t, couchdb.CreateNamedDoc(inst, command)) // command writer must not use a capture

	events, complete := capture.Events()
	require.True(t, complete)
	require.Len(t, events, 2)
	repeated, _ := capture.Events()
	require.Equal(t, events, repeated)
	require.NotEqual(t, events[0].ID, events[1].ID)

	node := testutils.StartRabbitMQ(t, false, false)
	conn, ch := testutils.CreateRabbitConnection(t, node)
	defer conn.Close()
	const queue, other = "twake-docs-side-service.drive-events.capture-alpha", "twake-docs-side-service.drive-events.capture-beta"
	for _, name := range []string{queue, other} {
		_, err := ch.QueueDeclare(name, false, true, false, false, nil)
		require.NoError(t, err)
	}
	broker := rabbitmq.NewRabbitMQConnection(node.AMQPURL)
	defer broker.Close()
	manager := rabbitmq.NewRabbitMQManager(broker, nil)
	service := &rabbitmq.RabbitMQService{Managers: map[string]*rabbitmq.RabbitMQManager{"twake": manager}}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	for _, want := range []struct{ kind, name, rev string }{
		{"created", file.DocName, createdRev}, {"updated", saved.DocName, saved.Rev()},
	} {
		event := events[0]
		events = events[1:]
		require.Equal(t, "capture-alpha", event.TwakeOrg)
		require.NoError(t, service.PublishDriveEventToDocs(ctx, inst, "capture-alpha", event))
		msg, ok, err := ch.Get(queue, true)
		require.NoError(t, err)
		require.True(t, ok)
		require.Equal(t, queue, msg.RoutingKey)
		require.Equal(t, event.ID, msg.MessageId)
		var received rabbitmq.CloudEvent
		require.NoError(t, json.Unmarshal(msg.Body, &received))
		require.Equal(t, "com.twake.drive.file."+want.kind+".v1", received.Type)
		require.Equal(t, "bob.example.org", received.TwakeActor)
		require.Equal(t, "capture-alpha", received.TwakeOrg)
		require.Equal(t, map[string]any{"id": file.ID(), "rev": want.rev, "instance": "alice.example.org", "external_id": "docs-pointer",
			"name": want.name, "dir_id": consts.RootDirID, "trashed": false}, received.Data)
	}
	for _, name := range []string{queue, other} {
		_, ok, err := ch.Get(name, true)
		require.NoError(t, err)
		require.False(t, ok)
	}
}

func TestDocsPointerCaptureBulkWrites(t *testing.T) {
	capture, index := docsIntegrationCapture(t)
	plain := vfs.NewCouchdbIndexer(capture.Instance)
	folder := &vfs.DirDoc{Type: consts.DirType, DocID: "parent", Fullpath: "/parent", DocName: "parent", DirID: consts.RootDirID}
	child := &vfs.DirDoc{Type: consts.DirType, DocID: "child", Fullpath: "/parent/child", DocName: "child", DirID: folder.ID()}
	for _, dir := range []*vfs.DirDoc{folder, child} {
		require.NoError(t, plain.CreateNamedDirDoc(dir))
	}
	nested := docsFixtureFile("nested", child.ID())
	stale := docsFixtureFile("stale", consts.RootDirID)
	for _, f := range []*vfs.FileDoc{nested, stale} {
		require.NoError(t, couchdb.CreateNamedDoc(capture.Instance, f))
	}
	current := stale.Clone().(*vfs.FileDoc)
	current.DocName = "still here"
	require.NoError(t, plain.UpdateFileDoc(stale, current))

	// Mix a real successful trash and a stale row. The latter must not emit.
	trash := nested.Clone().(*vfs.FileDoc)
	trash.Trashed = true
	bad := stale.Clone().(*vfs.FileDoc)
	bad.DocName = "not committed"
	require.NoError(t, couchdb.BulkUpdateDocs(capture, consts.Files, []any{bad, trash}, []any{stale, nested}))
	read, err := index.FileByID(nested.ID())
	require.NoError(t, err)
	require.True(t, read.Trashed)
	require.Equal(t, trash.Rev(), read.Rev())
	restore := read.Clone().(*vfs.FileDoc)
	restore.Trashed = false
	require.NoError(t, couchdb.BulkUpdateDocs(capture, consts.Files, []any{restore}, []any{read}))

	_, _, err = index.DeleteDirDocAndContent(folder, false)
	require.NoError(t, err)
	_, err = index.FileByID(nested.ID())
	require.ErrorIs(t, err, os.ErrNotExist)

	purge := docsFixtureFile("purge", consts.RootDirID)
	require.NoError(t, couchdb.CreateNamedDoc(capture.Instance, purge))
	require.NoError(t, index.BatchDelete([]couchdb.Doc{stale, purge}))
	independent, err := index.FileByID(stale.ID())
	require.NoError(t, err)
	require.Equal(t, current.Rev(), independent.Rev())
	require.Equal(t, "still here", independent.DocName)
	_, err = index.FileByID(purge.ID())
	require.ErrorIs(t, err, os.ErrNotExist)

	events, complete := capture.Events()
	require.True(t, complete)
	require.Len(t, events, 4)
	for i, want := range []struct{ kind, id string }{
		{"trashed", nested.ID()}, {"restored", nested.ID()}, {"destroyed", nested.ID()}, {"destroyed", purge.ID()},
	} {
		require.Equal(t, "com.twake.drive.file."+want.kind+".v1", events[i].Type)
		require.Equal(t, want.id, events[i].Data.(docsPointerData).ID)
	}
	require.Equal(t, trash.Rev(), events[0].Data.(docsPointerData).Revision)
	require.Equal(t, restore.Rev(), events[1].Data.(docsPointerData).Revision)
	changes, err := couchdb.GetChanges(capture.Instance, &couchdb.ChangesRequest{DocType: consts.Files})
	require.NoError(t, err)
	tombstones := map[string]string{}
	for _, row := range changes.Results {
		if row.Deleted {
			require.Len(t, row.Changes, 1)
			tombstones[row.DocID] = row.Changes[0].Rev
		}
	}
	for _, event := range events[2:] {
		data := event.Data.(docsPointerData)
		require.NotEmpty(t, tombstones[data.ID])
		require.Equal(t, tombstones[data.ID], data.Revision)
	}
}
