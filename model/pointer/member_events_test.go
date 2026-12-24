package pointer

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/stretchr/testify/require"
)

func memberEvents(t *testing.T, inst *instance.Instance) []eventMessage {
	t.Helper()
	jobs, err := job.GetAllJobs(inst)
	require.NoError(t, err)
	var events []eventMessage
	for _, j := range jobs {
		var msg eventMessage
		if j.WorkerType == WorkerEvents && json.Unmarshal(j.Message, &msg) == nil && msg.Member != nil {
			events = append(events, msg)
		}
	}
	return events
}

func TestDriveMemberEvents(t *testing.T) {
	inst := pointerInstance(t)
	withPointerSenders(t)
	s, root := ownedDrive(t, inst)
	bob := s.Members[1]
	publish := func(msg *eventMessage) []rabbitmq.PublishRequest {
		t.Helper()
		pub := &fakePublisher{}
		_, err := publishEvent(context.Background(), pub, inst, msg)
		require.NoError(t, err)
		return pub.requests
	}

	// A drive without a pointer of a side service tells nothing.
	holds, err := driveHoldsPointers(inst, s)
	require.NoError(t, err)
	require.False(t, holds)

	pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc")
	holds, err = driveHoldsPointers(inst, s)
	require.NoError(t, err)
	require.True(t, holds)
	// R9: the publication is an explicit setting, off by default, whatever
	// the senders are.
	config.GetConfig().PointerMemberEvents = false
	holds, err = driveHoldsPointers(inst, s)
	require.NoError(t, err)
	require.False(t, holds)
	config.GetConfig().PointerMemberEvents = true
	sharing.OnDriveMemberChange(inst, s, sharing.MemberRemoved, bob, time.Now().UTC())
	events := memberEvents(t, inst)
	require.Len(t, events, 1)
	removed := events[0]
	requests := publish(&removed)
	require.Len(t, requests, 1)

	// What the side service reads (platform-events.ts, driveMember).
	raw, err := json.Marshal(requests[0].Payload)
	require.NoError(t, err)
	var event struct {
		Type string         `json:"type"`
		Time string         `json:"time"`
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(raw, &event))
	require.Equal(t, "com.twake.drive.sharing.member.removed.v1", event.Type)
	require.NotEmpty(t, event.Time)
	require.Equal(t, map[string]any{
		"sharing_id": s.SID,
		"instance":   inst.Domain,
		"owner":      true,
		"drive":      true,
		"member":     "https://bob.example.net",
		"email":      "bob@example.com",
		"read_only":  true,
		"status":     sharing.MemberStatusReady,
	}, event.Data)

	// A member named by neither her instance nor her e-mail tells nothing.
	sharing.OnDriveMemberChange(inst, s, sharing.MemberAdded, sharing.Member{Status: sharing.MemberStatusReady}, time.Now().UTC())
	require.Len(t, memberEvents(t, inst), 1)

	// Once pushed, the event is published even when the drive is gone since.
	require.NoError(t, couchdb.DeleteDoc(inst, s))
	require.Len(t, publish(&removed), 1)
}

// Through a call of the sharing: an invitee who has not accepted is given
// nothing, so a change of her right tells nothing.
func TestDriveMemberEventFromTheSharing(t *testing.T) {
	inst := pointerInstance(t)
	withPointerSenders(t)
	s, root := ownedDrive(t, inst)
	pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc")

	require.NoError(t, s.AddReadOnlyFlag(inst, 2))
	require.True(t, s.Members[2].ReadOnly)
	require.Empty(t, memberEvents(t, inst))
}
