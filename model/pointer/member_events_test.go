package pointer

import (
	"encoding/json"
	"testing"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/pkg/config/config"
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
	conf := config.GetConfig()
	senders := conf.PointerSenders
	conf.PointerSenders = []config.PointerSender{testSenderConfig}
	t.Cleanup(func() { conf.PointerSenders = senders })
	s, root := ownedDrive(t, inst)
	bob := s.Members[1]

	// A drive without a pointer of a side service tells nothing.
	sharing.OnDriveMemberChange(inst, s, sharing.MemberUpdated, bob)
	require.Empty(t, memberEvents(t, inst))

	pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc")
	sharing.OnDriveMemberChange(inst, s, sharing.MemberRemoved, bob)
	events := memberEvents(t, inst)
	require.Len(t, events, 1)

	// What the side service reads (platform-events.ts, driveMember).
	raw, err := json.Marshal(memberRequest(inst, &events[0]).Payload)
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
	sharing.OnDriveMemberChange(inst, s, sharing.MemberAdded, sharing.Member{Status: sharing.MemberStatusMailNotSent})
	require.Len(t, memberEvents(t, inst), 1)
	require.Equal(t, rabbitmq.RoutingKeyDriveMemberRemoved, events[0].Type)
}

// Through a call of the sharing: the owner sets a member read-only.
func TestDriveMemberEventFromTheSharing(t *testing.T) {
	inst := pointerInstance(t)
	conf := config.GetConfig()
	senders := conf.PointerSenders
	conf.PointerSenders = []config.PointerSender{testSenderConfig}
	t.Cleanup(func() { conf.PointerSenders = senders })
	s, root := ownedDrive(t, inst)
	pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc")

	// Carol was invited by e-mail and has not accepted: no sync is needed.
	require.NoError(t, s.AddReadOnlyFlag(inst, 2))
	events := memberEvents(t, inst)
	require.Len(t, events, 1)
	require.Equal(t, rabbitmq.RoutingKeyDriveMemberUpdated, events[0].Type)
	require.Equal(t, &memberData{SharingID: s.SID, Instance: inst.Domain, Owner: true, Drive: true,
		Email: "carol@example.com", ReadOnly: true, Status: sharing.MemberStatusMailNotSent}, events[0].Member)
}
