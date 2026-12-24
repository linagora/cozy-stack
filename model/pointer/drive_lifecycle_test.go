package pointer

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/stretchr/testify/require"
)

// withDriveEvents turns on the events of every shared drive.
func withDriveEvents(t *testing.T) {
	t.Helper()
	withPointerSenders(t)
	conf := config.GetConfig()
	conf.PointerDriveEvents = true
	t.Cleanup(func() { conf.PointerDriveEvents = false })
}

func lifecycleEvents(t *testing.T, inst *instance.Instance, typ string) []eventMessage {
	t.Helper()
	jobs, err := job.GetAllJobs(inst)
	require.NoError(t, err)
	var events []eventMessage
	for _, j := range jobs {
		var msg eventMessage
		if j.WorkerType == WorkerEvents && json.Unmarshal(j.Message, &msg) == nil && msg.Type == typ {
			events = append(events, msg)
		}
	}
	return events
}

// A drive over the member limit, lowered once its members joined, is told
// created with every member.
func TestADriveOverTheMemberLimitIsToldCreatedWithEveryMember(t *testing.T) {
	inst := pointerInstance(t)
	withDriveEvents(t)
	conf := config.GetConfig()
	original := conf.Contexts
	t.Cleanup(func() { conf.Contexts = original })
	conf.Contexts = map[string]interface{}{config.DefaultInstanceContext: map[string]interface{}{"max_members_per_sharing": 1.0}}
	_, root := ownedDrive(t, inst)
	teamDrive(t, inst, root.ID(), sharing.Member{Status: sharing.MemberStatusReady, Email: "carol@example.com", Instance: "https://carol.example"})
	events := lifecycleEvents(t, inst, "com.twake.drive.sharing.drive.created.v1")
	require.Len(t, events, 1)
	require.Equal(t, []driveMember{
		{Member: inst.PageURL("", nil), Email: "alice@example.com", Status: sharing.MemberStatusOwner},
		{Member: "https://carol.example", Email: "carol@example.com", Status: sharing.MemberStatusReady},
	}, events[0].Created.Members)
}

func TestDriveCreatedEvent(t *testing.T) {
	inst := pointerInstance(t)
	withPointerSenders(t)
	_, root := ownedDrive(t, inst)
	member := sharing.Member{Status: sharing.MemberStatusMailNotSent, Email: "carol@example.com"}

	// The drive events are off: nothing is told.
	teamDrive(t, inst, root.ID(), member)
	require.Empty(t, lifecycleEvents(t, inst, "com.twake.drive.sharing.drive.created.v1"))

	withDriveEvents(t)
	s := teamDrive(t, inst, root.ID(), member)
	events := lifecycleEvents(t, inst, "com.twake.drive.sharing.drive.created.v1")
	require.Len(t, events, 1)

	pub := &fakePublisher{}
	sent, err := publishEvent(context.Background(), pub, inst, &events[0])
	require.NoError(t, err)
	require.True(t, sent)
	require.Len(t, pub.requests, 1)
	raw, err := json.Marshal(pub.requests[0].Payload)
	require.NoError(t, err)
	var event struct {
		Type string `json:"type"`
		Time string `json:"time"`
		Data struct {
			SharingID string   `json:"sharing_id"`
			Instance  string   `json:"instance"`
			Name      string   `json:"name"`
			FileIDs   []string `json:"file_ids"`
			Members   []map[string]any
			At        string `json:"at"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(raw, &event))
	require.Equal(t, "com.twake.drive.sharing.drive.created.v1", event.Type)
	require.NotEmpty(t, event.Time)
	require.Equal(t, event.Data.At, event.Time)
	require.Equal(t, s.SID, event.Data.SharingID)
	require.Equal(t, inst.Domain, event.Data.Instance)
	require.Equal(t, "Team", event.Data.Name)
	require.Equal(t, []string{root.ID()}, event.Data.FileIDs)
	require.Equal(t, []map[string]any{
		{"member": inst.PageURL("", nil), "email": "alice@example.com", "read_only": false, "status": sharing.MemberStatusOwner},
		{"member": "", "read_only": false, "status": sharing.MemberStatusMailNotSent},
	}, event.Data.Members)
}
