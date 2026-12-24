package pointer

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/tests/testutils"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/require"
)

// pointerInstance is an instance with a ready webapp declaring the pointers
// of the Docs mime type. Its slug is no "docs": the stack finds it by the mime.
func pointerInstance(t *testing.T) *instance.Instance {
	t.Helper()
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	// The stack consumes the commands: a trashed folder gets its trace.
	conf := config.GetConfig()
	commands := conf.PointerCommands
	conf.PointerCommands = true
	t.Cleanup(func() { conf.PointerCommands = commands })
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	installPointerApp(t, inst, "docsng", docsMime)
	return inst
}

func installPointerApp(t *testing.T, inst *instance.Instance, slug, mime string) {
	t.Helper()
	manifest := &couchdb.JSONDoc{Type: consts.Apps, M: map[string]interface{}{
		"_id": consts.Apps + "/" + slug, "slug": slug, "state": "ready", "magic_folder": "Docs",
		"pointers": []interface{}{map[string]interface{}{"mime": mime, "open": "/docs/{externalId}/"}},
	}}
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, manifest))
}

var testHandler = commandHandler{senders: map[string]config.PointerSender{testSender: testSenderConfig}}

func deliver(body []byte) error {
	return testHandler.Handle(context.Background(), amqp.Delivery{Exchange: rabbitmq.ExchangeDrive, RoutingKey: RoutingKeyBatch, UserId: testSender, Body: body})
}

func ensureOf(inst *instance.Instance, doc, name, role string) string {
	return fmt.Sprintf(`{"op":"ensure","instance":%q,"externalId":%q,"name":%q,"role":%q,"trashed":false,"asOf":"2026-12-23T10:00:00.123Z"}`,
		inst.Domain, doc, name, role)
}

// pointersOf lists the files with the server-owned identity of the document.
func pointersOf(t *testing.T, inst *instance.Instance, doc string) []*vfs.FileDoc {
	t.Helper()
	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	var files []*vfs.FileDoc
	for _, scope := range []string{ScopePersonal, ScopeDrive} {
		found, err := r.FindTrustedByExternalID(docsMime, doc, scope)
		require.NoError(t, err)
		files = append(files, found...)
	}
	return files
}

// livePointer is the one pointer of the document out of the trash.
func livePointer(t *testing.T, inst *instance.Instance, doc string) *vfs.FileDoc {
	t.Helper()
	files := pointersOf(t, inst, doc)
	require.Len(t, files, 1)
	return files[0]
}

func TestPersonalEnsureCreatesThePointer(t *testing.T) {
	inst := pointerInstance(t)
	// The folder of the batch is not where the pointer goes.
	_, err := vfs.Mkdir(inst.VFS(), "/Docs", nil)
	require.NoError(t, err)

	body := batchOf(ensureOf(inst, "doc-1", "Plan.docs-note", "owner"))
	require.NoError(t, deliver(body))
	files := pointersOf(t, inst, "doc-1")
	require.Len(t, files, 1)
	file := files[0]
	require.Equal(t, "Plan.docs-note", file.DocName)
	require.Equal(t, docsMime, file.Mime)
	require.Zero(t, file.ByteSize)
	require.Equal(t, &vfs.Pointer{ExternalID: "doc-1", Role: "owner",
		AsOf: time.Date(2026, 12, 23, 10, 0, 0, 123e6, time.UTC)}, file.Pointer)
	require.Equal(t, "docs-side-service", file.CozyMetadata.CreatedByApp)
	path, err := file.Path(inst.VFS())
	require.NoError(t, err)
	require.Equal(t, "/Docs (1)/Plan.docs-note", path)

	// A redelivery finds the pointer: nothing more.
	require.NoError(t, deliver(body))
	again := pointersOf(t, inst, "doc-1")
	require.Len(t, again, 1)
	require.Equal(t, file.Rev(), again[0].Rev())
}

func TestPersonalEnsureLeavesAPointerTheyMoved(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	require.NoError(t, deliver(batchOf(
		ensureOf(inst, "moved", "Moved.docs-note", "owner"),
		ensureOf(inst, "trashed", "Trashed.docs-note", "editor"),
	)))
	elsewhere, err := vfs.Mkdir(fs, "/Projects", nil)
	require.NoError(t, err)
	moved := pointersOf(t, inst, "moved")[0]
	_, err = vfs.ModifyFileMetadata(fs, moved, &vfs.DocPatch{DirID: &elsewhere.DocID})
	require.NoError(t, err)
	trashed := pointersOf(t, inst, "trashed")[0]
	trashed.CozyMetadata.UpdatedAt = time.Now() // as the files API records a gesture
	_, err = vfs.TrashFile(fs, trashed)
	require.NoError(t, err)

	require.NoError(t, deliver(batchOf(
		ensureOf(inst, "moved", "Moved.docs-note", "owner"),
		ensureOf(inst, "trashed", "Trashed.docs-note", "editor"),
	)))
	files := pointersOf(t, inst, "moved")
	require.Len(t, files, 1)
	require.Equal(t, elsewhere.ID(), files[0].DirID)
	require.Empty(t, pointersOf(t, inst, "trashed"), "the pointer in the trash stays the only one")
}

func TestPersonalEnsureCountsAPointerInAnOwnedDrive(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	root, err := vfs.Mkdir(fs, "/Team", nil)
	require.NoError(t, err)
	drive := &sharing.Sharing{Owner: true, Active: true, Drive: true,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{root.ID()}}}}
	require.NoError(t, couchdb.CreateDoc(inst, drive))
	inDrive, err := vfs.NewFileDoc("Plan.docs-note", root.ID(), 0, nil, docsMime, "", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	inDrive.SetNewPointer(vfs.Pointer{ExternalID: "doc"})
	f, err := fs.CreateFile(inDrive, nil)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	require.NoError(t, deliver(batchOf(ensureOf(inst, "doc", "Plan.docs-note", "owner"))))
	// The owner sees the pointer in her drive: nothing is created next to it.
	files := pointersOf(t, inst, "doc")
	require.Len(t, files, 1)
	require.Equal(t, inDrive.ID(), files[0].ID())
}

func TestPersonalEnsureSuffixesATakenName(t *testing.T) {
	inst := pointerInstance(t)
	require.NoError(t, deliver(batchOf(
		ensureOf(inst, "first", "Sans titre.docs-note", "owner"),
		ensureOf(inst, "second", "Sans titre.docs-note", "owner"),
	)))
	require.Equal(t, "Sans titre.docs-note", pointersOf(t, inst, "first")[0].DocName)
	require.Equal(t, "Sans titre (2).docs-note", pointersOf(t, inst, "second")[0].DocName)
}

func TestPersonalEnsureOnSeveralInstances(t *testing.T) {
	alice := pointerInstance(t)
	bob := testutils.NewSetup(t, t.Name()+"bob").GetTestInstance()
	installPointerApp(t, bob, "docsng", docsMime)
	require.NoError(t, deliver(batchOf(
		ensureOf(alice, "doc", "Plan.docs-note", "owner"),
		ensureOf(bob, "doc", "Plan.docs-note", "editor"),
	)))
	require.Equal(t, "owner", pointersOf(t, alice, "doc")[0].Pointer.Role)
	require.Equal(t, "editor", pointersOf(t, bob, "doc")[0].Pointer.Role)
}

func TestPersonalEnsureRefusals(t *testing.T) {
	inst := pointerInstance(t)
	other := testutils.NewSetup(t, t.Name()+"none").GetTestInstance()
	twice := testutils.NewSetup(t, t.Name()+"twice").GetTestInstance()
	installPointerApp(t, twice, "docsng", docsMime)
	installPointerApp(t, twice, "docs", docsMime)
	for name, item := range map[string]string{
		"unknown instance":    strings.ReplaceAll(ensureOf(inst, "doc", "Plan.docs-note", "owner"), inst.Domain, "unknown.cozy.local"),
		"no app declares it":  ensureOf(other, "doc", "Plan.docs-note", "owner"),
		"two apps declare it": ensureOf(twice, "doc", "Plan.docs-note", "owner"),
	} {
		t.Run(name, func(t *testing.T) {
			// The refused item does not stop the others of the batch.
			err := deliver(batchOf(item, ensureOf(inst, name, "Other.docs-note", "owner")))
			require.ErrorIs(t, err, rabbitmq.ErrMalformed)
			require.Len(t, pointersOf(t, inst, name), 1)
		})
	}
	require.Empty(t, pointersOf(t, other, "doc"))
	require.Empty(t, pointersOf(t, twice, "doc"))
}

func TestPersonalEnsureRefusesAnAppWithoutFolder(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	manifest := &couchdb.JSONDoc{Type: consts.Apps, M: map[string]interface{}{
		"_id": consts.Apps + "/docsng", "slug": "docsng", "state": "ready",
		"pointers": []interface{}{map[string]interface{}{"mime": docsMime}},
	}}
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, manifest))
	err := deliver(batchOf(ensureOf(inst, "doc", "Plan.docs-note", "owner")))
	require.ErrorIs(t, err, rabbitmq.ErrMalformed)
	require.Empty(t, pointersOf(t, inst, "doc"))
}

func TestCommandHandlerRoutingKeys(t *testing.T) {
	err := testHandler.Handle(context.Background(), amqp.Delivery{RoutingKey: RoutingKeyDescribe, UserId: testSender, Body: []byte(`{}`)})
	require.ErrorIs(t, err, rabbitmq.ErrMalformed)
}
