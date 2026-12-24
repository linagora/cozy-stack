package pointer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/gofrs/uuid/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEventWants(t *testing.T) {
	pointer := capture.Item{ID: "f1", Type: consts.FileType, Pointer: &vfs.Pointer{ExternalID: "doc"}}
	plain := capture.Item{ID: "f2", Type: consts.FileType}
	folder := capture.Item{ID: "d1", Type: consts.DirType}

	require.True(t, wantsEvent(capture.Event{Action: capture.Trashed, Item: pointer}))
	require.True(t, wantsEvent(capture.Event{Action: capture.Restored, Item: pointer}))
	require.False(t, wantsEvent(capture.Event{Action: capture.Created, Item: pointer}))
	require.False(t, wantsEvent(capture.Event{Action: capture.Trashed, Item: plain}))
	require.False(t, wantsEvent(capture.Event{Action: capture.Trashed, Item: folder}))

	// The rename of a pointer is told only with pointers.rename_events on.
	config.UseTestFile(t)
	require.False(t, wantsEvent(capture.Event{Action: capture.Renamed, Item: pointer}), "off by default")
	config.GetConfig().PointerRenameEvents = true
	t.Cleanup(func() { config.GetConfig().PointerRenameEvents = false })
	// Of any app: Grist reads it as Docs does.
	pointer.Mime = "application/vnd.twake.grist"
	require.True(t, wantsEvent(capture.Event{Action: capture.Renamed, Item: pointer}))
	pointer.Mime = "application/vnd.twake.docs"
	require.True(t, wantsEvent(capture.Event{Action: capture.Renamed, Item: pointer}))
	require.False(t, wantsEvent(capture.Event{Action: capture.Updated, Item: pointer}))
	require.False(t, wantsEvent(capture.Event{Action: capture.Renamed, Item: plain}))
	pointer.Pointer.CopyOf = "source"
	require.False(t, wantsEvent(capture.Event{Action: capture.Renamed, Item: pointer}))
	pointer.Pointer.CopyOf = ""
	pointer.Pointer.ExternalID = ""
	require.False(t, wantsEvent(capture.Event{Action: capture.Renamed, Item: pointer}))
}

func TestEventRequest(t *testing.T) {
	inst := &instance.Instance{Domain: "alice.example.net", OIDCID: "alice-sub", OrgID: "acme", ContextName: "twake"}
	written := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	item := capture.Item{
		ID: "f1", Type: consts.FileType, Name: "Plan.docs-note", DirID: consts.TrashDirID,
		Mime: "application/vnd.twake.docs", Pointer: &vfs.Pointer{ExternalID: "doc", Role: "editor"},
		UpdatedAt: written,
	}
	const common = `"id": "f1", "instance": "alice.example.net", "dir_id": "io.cozy.files.trash-dir",
		"name": "Plan.docs-note", "mime": "application/vnd.twake.docs",
		"metadata": {"externalId": "doc", "externalRole": "editor"}, "updated_at": "2026-12-21T10:00:00Z"`
	const owner = `"actor": {"sub": "alice-sub", "email": "alice@example.net"}`
	const author = `"author": {"instance": "bob.example.net", "email": "bob@example.net"}`
	bob := capture.Actor{Name: "Bob", Email: "bob@example.net", Domain: "bob.example.net"}
	bobService := bob
	bobService.Service = true
	throughDrive := capture.Via{Type: capture.ViaSharing, ID: "drive"}

	for _, tc := range []struct {
		name   string
		origin capture.Origin
		want   string
	}{
		{"owner", capture.Origin{Actor: capture.Actor{Domain: inst.Domain, Owner: true}},
			`{` + common + `, "by": "owner", ` + owner + `}`},
		{"member", capture.Origin{Actor: bob, Via: throughDrive},
			`{` + common + `, "by": "member", ` + owner + `, ` + author + `}`},
		{"link", capture.Origin{Actor: capture.Actor{Anonymous: true}, Via: capture.Via{Type: capture.ViaLink, ID: "perm"}},
			`{` + common + `, "by": "link"}`},
		{"other", capture.Origin{Actor: capture.Actor{Name: "App", Domain: "other.example.net"}},
			`{` + common + `, "by": "other"}`},
		{"service of the owner", capture.Origin{Actor: capture.Actor{Domain: inst.Domain, Owner: true, Service: true}},
			`{` + common + `, "by": "other"}`},
		{"service of a member", capture.Origin{Actor: bobService, Via: throughDrive},
			`{` + common + `, "by": "other"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The capture comes after the write: the event takes the time of the write.
			e := capture.Event{Action: capture.Trashed, Item: item, Origin: tc.origin, Time: written.Add(time.Second)}
			msg, err := newEventMessage(e)
			require.NoError(t, err)
			req := eventRequest(inst, "alice@example.net", msg)
			require.Equal(t, "twake", req.ContextName)
			require.Equal(t, rabbitmq.ExchangeActivity, req.Exchange)
			require.Equal(t, rabbitmq.RoutingKeyDriveFileTrashed, req.RoutingKey)
			event := req.Payload.(rabbitmq.CloudEvent)
			require.Equal(t, msg.ID, event.ID)
			require.Equal(t, msg.ID, req.MessageID)
			require.Equal(t, uuid.V7, uuid.Must(uuid.FromString(event.ID)).Version())
			require.Equal(t, "acme", event.TwakeOrg)
			require.Equal(t, written, event.Time)
			data, err := json.Marshal(event.Data)
			require.NoError(t, err)
			require.JSONEq(t, tc.want, string(data))
		})
	}

	t.Run("organization instance, copy and restore", func(t *testing.T) {
		org := &instance.Instance{Domain: "acme.example.net", OIDCID: "acme-sub", OrgID: "acme"}
		require.True(t, org.IsOrganizationInstance())
		copied := item
		copied.DirID = "parent"
		copied.Pointer = &vfs.Pointer{ExternalID: "doc", CopyOf: "f0"}
		e := capture.Event{Action: capture.Restored, Item: copied, Origin: capture.Origin{Actor: bob, Via: throughDrive}}
		msg, err := newEventMessage(e)
		require.NoError(t, err)
		req := eventRequest(org, "", msg)
		require.Equal(t, rabbitmq.RoutingKeyDriveFileRestored, req.RoutingKey)
		data, err := json.Marshal(req.Payload.(rabbitmq.CloudEvent).Data)
		require.NoError(t, err)
		require.JSONEq(t, `{"id": "f1", "instance": "acme.example.net", "dir_id": "parent",
			"name": "Plan.docs-note", "mime": "application/vnd.twake.docs",
			"metadata": {"externalId": "doc", "externalCopyOf": "f0"}, "updated_at": "2026-12-21T10:00:00Z",
			"by": "member", `+author+`}`, string(data))
	})

	t.Run("no time of write", func(t *testing.T) {
		noTime := item
		noTime.UpdatedAt = time.Time{}
		msg, err := newEventMessage(capture.Event{Action: capture.Trashed, Item: noTime, Time: written})
		require.NoError(t, err)
		require.Equal(t, written, msg.Data.UpdatedAt)
	})
}

func TestEventRetry(t *testing.T) {
	require.True(t, retryEvent(nil))
	require.True(t, retryEvent(errors.New("broker down")))
	require.True(t, retryEvent(fmt.Errorf("rabbitmq publish: %w", context.DeadlineExceeded)))
	require.False(t, retryEvent(&rabbitmq.PublishReturnedError{}))
	require.False(t, retryEvent(fmt.Errorf("%w: %q", rabbitmq.ErrManagerNotFound, "twake")))
	require.False(t, retryEvent(fmt.Errorf("rabbitmq publish: connect: %w", context.Canceled)))
}

type fakePublisher struct {
	requests []rabbitmq.PublishRequest
	errs     []error
}

func (p *fakePublisher) Publish(_ context.Context, req rabbitmq.PublishRequest) error {
	p.requests = append(p.requests, req)
	if len(p.errs) == 0 {
		return nil
	}
	err := p.errs[0]
	p.errs = p.errs[1:]
	return err
}

func TestEventWorker(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	inst.OIDCID = "owner-sub"
	email, err := inst.SettingsEMail()
	require.NoError(t, err)

	e := capture.Event{
		Action: capture.Trashed,
		Item: capture.Item{ID: "f1", Type: consts.FileType, Name: "Plan.docs-note", DirID: consts.TrashDirID,
			Mime: "application/vnd.twake.docs", Pointer: &vfs.Pointer{ExternalID: "doc"}},
		Origin: capture.Origin{Actor: capture.Actor{Domain: inst.Domain, Owner: true}},
	}

	t.Run("a pointer event pushes a job", func(t *testing.T) {
		capture.Record(inst, e)
		jobs, err := job.GetAllJobs(inst)
		require.NoError(t, err)
		var pushed []eventMessage
		for _, j := range jobs {
			if j.WorkerType == WorkerEvents {
				var msg eventMessage
				require.NoError(t, json.Unmarshal(j.Message, &msg))
				pushed = append(pushed, msg)
			}
		}
		require.Len(t, pushed, 1)
		assert.Equal(t, rabbitmq.RoutingKeyDriveFileTrashed, pushed[0].Type)
		assert.Equal(t, "f1", pushed[0].Data.ID)
		assert.NotEmpty(t, pushed[0].ID)
	})

	msg, err := newEventMessage(e)
	require.NoError(t, err)
	run := func(pub *fakePublisher) error {
		raw, err := job.NewMessage(msg)
		require.NoError(t, err)
		j := &job.Job{JobID: "job", Domain: inst.Domain, Message: raw}
		ctx, cancel := job.NewTaskContext(WorkerEvents+"/0", j, inst)
		defer cancel()
		ctx.Publisher = pub
		return workEvent(ctx)
	}

	t.Run("a retry sends the same event", func(t *testing.T) {
		pub := &fakePublisher{errs: []error{errors.New("broker down")}}
		require.Error(t, run(pub))
		require.NoError(t, run(pub))
		require.Len(t, pub.requests, 2)
		for _, req := range pub.requests {
			event := req.Payload.(rabbitmq.CloudEvent)
			assert.Equal(t, msg.ID, event.ID)
			assert.Equal(t, msg.ID, req.MessageID)
			assert.Equal(t, &eventOwner{Sub: "owner-sub", Email: email}, event.Data.(fileData).Owner)
		}
	})

	t.Run("no RabbitMQ", func(t *testing.T) {
		require.NoError(t, run(&fakePublisher{errs: []error{rabbitmq.ErrNotConfigured}}))
	})
}
