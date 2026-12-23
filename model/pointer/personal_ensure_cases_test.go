package pointer

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/require"
)

func TestCommandHandlerKnowsItsSenders(t *testing.T) {
	inst := pointerInstance(t)
	body := batchOf(ensureOf(inst, "doc", "Plan.docs-note", "owner"))
	for _, user := range []string{"", "twake-grist", "guest"} {
		err := testHandler.Handle(context.Background(), amqp.Delivery{RoutingKey: RoutingKeyBatch, UserId: user, Body: body})
		require.ErrorIs(t, err, rabbitmq.ErrMalformed, user)
	}
	other := commandHandler{senders: map[string]config.PointerSender{testSender: {App: "grist-side-service", Mimes: []string{docsMime}}}}
	err := other.Handle(context.Background(), amqp.Delivery{RoutingKey: RoutingKeyBatch, UserId: testSender, Body: body})
	require.ErrorIs(t, err, rabbitmq.ErrMalformed, "the app of the batch is the sender's")
	grist := commandHandler{senders: map[string]config.PointerSender{"twake-grist": {App: "docs-side-service", Mimes: []string{"application/vnd.twake.grist"}}}}
	err = grist.Handle(context.Background(), amqp.Delivery{RoutingKey: RoutingKeyBatch, UserId: "twake-grist", Body: body})
	require.ErrorIs(t, err, rabbitmq.ErrMalformed, "Grist writes no Docs pointer")
	require.Empty(t, pointersOf(t, inst, "doc"))
}

func TestPersonalEnsuresOfOneInstanceTakeTurns(t *testing.T) {
	inst := pointerInstance(t)
	body := batchOf(ensureOf(inst, "doc", "Plan.docs-note", "owner"))
	errs := make(chan error, 8)
	for range cap(errs) {
		go func() { errs <- deliver(body) }()
	}
	for range cap(errs) {
		require.NoError(t, <-errs)
	}
	require.Len(t, pointersOf(t, inst, "doc"), 1)
}

func TestPersonalEnsurePlaces(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	root, err := vfs.Mkdir(fs, "/Team", nil)
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{root.ID()}}}}))
	write := func(dirID, doc string) *vfs.FileDoc {
		file, err := vfs.NewFileDoc(doc+".docs-note", dirID, 0, nil, docsMime, "", time.Now(), false, false, false, nil)
		require.NoError(t, err)
		file.SetNewPointer(vfs.Pointer{ExternalID: doc})
		f, err := fs.CreateFile(file, nil)
		require.NoError(t, err)
		require.NoError(t, f.Close())
		return file
	}
	_, err = vfs.TrashFile(fs, write(root.ID(), "trashed-from-drive"))
	require.NoError(t, err)
	lost, err := vfs.Mkdir(fs, "/Lost", nil)
	require.NoError(t, err)
	orphan := write(lost.ID(), "orphan")
	require.NoError(t, couchdb.DeleteDoc(inst, lost))

	require.NoError(t, deliver(batchOf(
		ensureOf(inst, "trashed-from-drive", "Drive.docs-note", "owner"),
		ensureOf(inst, "orphan", "Orphan.docs-note", "owner"),
	)))
	require.Len(t, pointersOf(t, inst, "trashed-from-drive"), 1, "a pointer of the drive in the trash is not the personal one")
	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	has, err := r.HasPersonalPointer(docsMime, "orphan")
	require.NoError(t, err)
	require.True(t, has, "a pointer in no known place may be the personal one")
	stored := &vfs.FileDoc{}
	require.NoError(t, couchdb.GetDoc(inst, consts.Files, orphan.ID(), stored))
	require.Equal(t, orphan.Rev(), stored.Rev())
}

func TestStoredPointerIdentityIsTheStacks(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	create := func(doc *vfs.FileDoc) *vfs.Pointer {
		t.Helper()
		f, err := fs.CreateFile(doc, nil)
		require.NoError(t, err)
		require.NoError(t, f.Close())
		stored := &vfs.FileDoc{}
		require.NoError(t, couchdb.GetDoc(inst, consts.Files, doc.ID(), stored))
		return stored.Pointer
	}
	newDoc := func(name string) *vfs.FileDoc {
		doc, err := vfs.NewFileDoc(name, consts.RootDirID, 0, nil, docsMime, "", time.Now(), false, false, false, nil)
		require.NoError(t, err)
		return doc
	}
	forged := newDoc("Forged.docs-note")
	require.NoError(t, json.Unmarshal([]byte(`{"pointer":{"externalId":"doc"}}`), forged))
	require.Nil(t, create(forged))
	source := newDoc("Source.docs-note")
	source.SetNewPointer(vfs.Pointer{ExternalID: "doc"})
	cloned := source.Clone().(*vfs.FileDoc)
	cloned.DocName = "Clone.docs-note"
	cloned.MD5Sum = nil // the clone of a nil checksum is an empty one
	require.Nil(t, create(cloned))
	require.Equal(t, &vfs.Pointer{ExternalID: "doc"}, create(source))
}

func TestBackOffDelay(t *testing.T) {
	for headers, want := range map[*amqp.Table]time.Duration{
		{}:                                  time.Second,
		{"x-delivery-count": int64(1)}:      2 * time.Second,
		{"x-delivery-count": int32(3)}:      8 * time.Second,
		{"x-delivery-count": int64(9)}:      16 * time.Second,
		{"x-delivery-count": "not a count"}: time.Second,
	} {
		require.Equal(t, want, backOffDelay(amqp.Delivery{Headers: *headers}))
	}
}

func TestPersonalEnsureFindsARenamedPointer(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	body := batchOf(ensureOf(inst, "doc", "Plan.docs-note", "owner"))
	require.NoError(t, deliver(body))
	for _, patch := range []*vfs.DocPatch{
		// What Drive sends on a rename: the whole document, its class included.
		{Name: ptr("Plan Q1.docs-note"), Class: ptr("application")},
		{Name: ptr("Plan")},
	} {
		renamed, err := vfs.ModifyFileMetadata(fs, livePointer(t, inst, "doc"), patch)
		require.NoError(t, err)
		require.Equal(t, docsMime, renamed.Mime)
		require.NoError(t, deliver(body))
		require.Equal(t, renamed.ID(), livePointer(t, inst, "doc").ID())
	}
}

func ptr[T any](v T) *T { return &v }
