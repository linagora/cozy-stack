package pointer

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/cozy/cozy-stack/client/auth"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/messaging"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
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

// A drive that holds no pointer is told only when the drive events are on.
func TestDriveWithoutPointerIsToldOnlyWhenTheDriveEventsAreOn(t *testing.T) {
	inst := pointerInstance(t)
	withPointerSenders(t)
	s, _ := ownedDrive(t, inst)
	s.Members[3].Instance = "https://dave.example.net"
	s.Credentials = make([]sharing.Credentials, len(s.Members)-1)
	for i := range s.Credentials {
		s.Credentials[i].AccessToken = &auth.AccessToken{}
	}
	require.NoError(t, couchdb.UpdateDoc(inst, s))

	require.NoError(t, s.RevokeMember(inst, 1))
	require.Empty(t, memberEvents(t, inst))

	// What the sharing reads about the drive is kept per instance of Sharing.
	withDriveEvents(t)
	s, err := sharing.FindSharing(inst, s.SID)
	require.NoError(t, err)
	require.NoError(t, s.RevokeMember(inst, 3))
	events := memberEvents(t, inst)
	require.Len(t, events, 1)
	require.Equal(t, "com.twake.drive.sharing.member.removed.v1", events[0].Type)
	require.Equal(t, s.SID, events[0].Member.SharingID)
}

func TestDescribeOfADriveWithoutPointer(t *testing.T) {
	inst := pointerInstance(t)
	s, _ := ownedDrive(t, inst)
	var published []messaging.PublishRequest
	pub := publisherFunc(func(req messaging.PublishRequest) error {
		published = append(published, req)
		return nil
	})
	describeAs := func(sender config.PointerSender) error {
		return describeDrive(context.Background(), pub, sender, []byte(`{"instance":"`+inst.Domain+`","sharing_id":"`+s.SID+`"}`))
	}

	require.ErrorIs(t, describeAs(testSenderConfig), rabbitmq.ErrMalformed)
	require.Empty(t, published)

	// Another sender is refused as well, until the drive events are on.
	other := config.PointerSender{User: "twake-grist", App: "grist-side-service", Mimes: []string{"application/vnd.twake.grist"}}
	require.ErrorIs(t, describeAs(other), rabbitmq.ErrMalformed)
	require.Empty(t, published)

	withDriveEvents(t)
	require.NoError(t, describeAs(testSenderConfig))
	require.NoError(t, describeAs(other))
	require.Len(t, published, 2)
	require.Equal(t, RoutingKeyDriveState, published[0].RoutingKey)
}

// The drive events do not need the member events.
func TestDriveEventsAloneTurnOnTheEventsOfEveryDrive(t *testing.T) {
	inst := pointerInstance(t)
	withDriveEvents(t)
	config.GetConfig().PointerMemberEvents = false
	_, root := ownedDrive(t, inst)

	s := teamDrive(t, inst, root.ID())
	require.Len(t, lifecycleEvents(t, inst, "com.twake.drive.sharing.drive.created.v1"), 1)
	holds, err := driveHoldsPointers(inst, s)
	require.NoError(t, err)
	require.True(t, holds)
}
