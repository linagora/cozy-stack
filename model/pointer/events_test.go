package pointer

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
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
}

func TestEventRequest(t *testing.T) {
	inst := &instance.Instance{Domain: "alice.example.net", OIDCID: "alice-sub", OrgID: "acme", ContextName: "twake"}
	at := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	item := capture.Item{
		ID: "f1", Type: consts.FileType, Name: "Plan.docs-note", DirID: consts.TrashDirID,
		Mime: "application/vnd.twake.docs", Pointer: &vfs.Pointer{ExternalID: "doc", Role: "editor"},
	}
	const common = `"id": "f1", "instance": "alice.example.net", "dir_id": "io.cozy.files.trash-dir",
		"name": "Plan.docs-note", "mime": "application/vnd.twake.docs",
		"metadata": {"externalId": "doc", "externalRole": "editor"}, "updated_at": "2026-12-21T10:00:00Z"`
	const owner = `"actor": {"sub": "alice-sub", "email": "alice@example.net"}`

	for _, tc := range []struct {
		name   string
		origin capture.Origin
		want   string
	}{
		{"owner", capture.Origin{Actor: capture.Actor{Domain: inst.Domain, Owner: true}},
			`{` + common + `, "by": "owner", ` + owner + `}`},
		{"member", capture.Origin{
			Actor: capture.Actor{Name: "Bob", Email: "bob@example.net", Domain: "bob.example.net"},
			Via:   capture.Via{Type: capture.ViaSharing, ID: "drive"},
		}, `{` + common + `, "by": "member", ` + owner + `, "author": {"instance": "bob.example.net", "email": "bob@example.net"}}`},
		{"link", capture.Origin{Actor: capture.Actor{Anonymous: true}, Via: capture.Via{Type: capture.ViaLink, ID: "perm"}},
			`{` + common + `, "by": "link"}`},
		{"other", capture.Origin{Actor: capture.Actor{Name: "App", Domain: "other.example.net"}},
			`{` + common + `, "by": "other"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := capture.Event{Action: capture.Trashed, Item: item, Origin: tc.origin, Time: at}
			req := eventRequest(inst, "job-1", "alice@example.net", e)
			require.Equal(t, "twake", req.ContextName)
			require.Equal(t, rabbitmq.ExchangeActivity, req.Exchange)
			require.Equal(t, "com.twake.drive.file.trashed.v1", req.RoutingKey)
			event := req.Payload.(rabbitmq.CloudEvent)
			require.Equal(t, "job-1", event.ID)
			require.Equal(t, "acme", event.TwakeOrg)
			require.Equal(t, at, event.Time)
			data, err := json.Marshal(event.Data)
			require.NoError(t, err)
			require.JSONEq(t, tc.want, string(data))
		})
	}

	t.Run("copy, organization instance and restore", func(t *testing.T) {
		org := &instance.Instance{Domain: "acme.example.net"}
		copied := item
		copied.Pointer = &vfs.Pointer{ExternalID: "doc", CopyOf: "f0"}
		e := capture.Event{Action: capture.Restored, Item: copied, Origin: capture.Origin{Actor: capture.Actor{Owner: true}}, Time: at}
		req := eventRequest(org, "job-2", "", e)
		require.Equal(t, "com.twake.drive.file.restored.v1", req.RoutingKey)
		data, err := json.Marshal(req.Payload.(rabbitmq.CloudEvent).Data)
		require.NoError(t, err)
		require.JSONEq(t, `{"id": "f1", "instance": "acme.example.net", "dir_id": "io.cozy.files.trash-dir",
			"name": "Plan.docs-note", "mime": "application/vnd.twake.docs",
			"metadata": {"externalId": "doc", "externalCopyOf": "f0"}, "updated_at": "2026-12-21T10:00:00Z", "by": "owner"}`, string(data))
	})
}

func TestEventJobMessage(t *testing.T) {
	e := capture.Event{
		Action: capture.Trashed,
		Item:   capture.Item{ID: "f1", Type: consts.FileType, Pointer: &vfs.Pointer{ExternalID: "doc", Role: "editor"}},
		Origin: capture.Origin{Actor: capture.Actor{Email: "bob@example.net", Domain: "bob.example.net"}, Via: capture.Via{Type: capture.ViaSharing, ID: "drive"}},
		Time:   time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC),
	}
	msg, err := job.NewMessage(e)
	require.NoError(t, err)
	var got capture.Event
	require.NoError(t, json.Unmarshal(msg, &got))
	require.Equal(t, e, got)
}
