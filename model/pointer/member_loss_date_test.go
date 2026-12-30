package pointer

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/messaging"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/require"
)

// The drive is listed between the trace of the removal of its last member and
// the save: the list still names her. The removal, first sent or sent again,
// is dated after that list, so Docs and Grist do not drop it as older, and
// the drive deleted gives no later list to correct it.
func TestARemovalIsDatedAfterAListReadBeforeItIsSaved(t *testing.T) {
	inst := pointerInstance(t)
	withPointerSenders(t)
	root, err := vfs.Mkdir(inst.VFS(), "/Team", nil)
	require.NoError(t, err)
	s := teamDrive(t, inst, root.ID(), bobReady, carolInv)
	pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc")

	var listed []time.Time
	h := commandHandler{senders: testHandler.senders, publisher: publisherFunc(func(req messaging.PublishRequest) error {
		state := req.Payload.(rabbitmq.CloudEvent).Data.(driveState)
		require.Len(t, state.Members, 3, "the owner, Bob still ready, and Carol")
		listed = append(listed, state.At)
		return nil
	})}
	write := sharing.WriteDriveMemberTrace
	sharing.WriteDriveMemberTrace = func(inst *instance.Instance, s *sharing.Sharing, change sharing.MemberChange, m sharing.Member, previous string, at time.Time) error {
		if err := write(inst, s, change, m, previous, at); err != nil {
			return err
		}
		return h.Handle(context.Background(), amqp.Delivery{RoutingKey: RoutingKeyDescribe, UserId: testSender,
			Body: fmt.Appendf(nil, `{"instance":%q,"sharing_id":%q}`, inst.Domain, s.SID)})
	}
	t.Cleanup(func() { sharing.WriteDriveMemberTrace = write })

	// Through the call of the route, which deletes the drive.
	require.NoError(t, s.RevokeRecipient(inst, 2))
	require.Empty(t, listed, "Carol was only invited")
	require.NoError(t, s.RevokeRecipient(inst, 1))
	require.Len(t, listed, 1)
	_, err = sharing.FindSharing(inst, s.SID)
	require.True(t, couchdb.IsNotFoundError(err), "the drive is deleted")

	pushed := memberEvents(t, inst)
	require.Len(t, pushed, 1)
	require.Equal(t, rabbitmq.RoutingKeyDriveMemberRemoved, pushed[0].Type)
	require.True(t, pushed[0].Time.After(listed[0]), "first sent after the list")

	// The job is lost: the check sends it again, under the same ID, dated
	// when it reads the drive.
	loss := memberLosses(t, inst)[0]
	pub := &fakePublisher{}
	before := time.Now().UTC()
	require.NoError(t, runJob(t, inst, WorkerMemberLoss, &lossCheck{Trace: loss.DocID, Delay: firstLossCheck}, pub, checkMemberLoss))
	require.Len(t, pub.requests, 1)
	event := pub.requests[0].Payload.(rabbitmq.CloudEvent)
	require.Equal(t, pushed[0].ID, event.ID)
	require.False(t, event.Time.Before(before), "sent again: dated anew")
}
