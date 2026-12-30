package pointer

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/messaging"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/require"
)

// describeOf asks the state of a drive as the side service does, and returns
// what the stack published.
func describeOf(t *testing.T, inst *instance.Instance, sid string) ([]driveState, error) {
	t.Helper()
	var states []driveState
	h := commandHandler{senders: testHandler.senders, publisher: publisherFunc(func(req messaging.PublishRequest) error {
		states = append(states, req.Payload.(rabbitmq.CloudEvent).Data.(driveState))
		return nil
	})}
	err := h.Handle(context.Background(), amqp.Delivery{RoutingKey: RoutingKeyDescribe, UserId: testSender,
		Body: fmt.Appendf(nil, `{"instance":%q,"sharing_id":%q}`, inst.Domain, sid)})
	return states, err
}

// requireEndedOwner checks that the ended state of a person's drive names its
// owner apart from the members, as the owner of a live state is: she keeps
// the documents that were in it.
func requireEndedOwner(t *testing.T, inst *instance.Instance, email string, state driveState) {
	t.Helper()
	require.NotNil(t, state.Owner)
	require.Equal(t, inst.PageURL("", nil), state.Owner.Member)
	require.Equal(t, email, state.Owner.Email)
	require.Equal(t, sharing.MemberStatusOwner, state.Owner.Status)
	require.False(t, state.Owner.ReadOnly)
}

// A drive its owner revoked, kept or deleted since, is told ended: no member,
// dated when it ended, so a state read before does not outlive it, and one
// read after (the drive given again) does.
func TestTheStateOfAnEndedDrive(t *testing.T) {
	t.Run("revoked and kept", func(t *testing.T) {
		inst := pointerInstance(t)
		withPointerSenders(t)
		s, _ := ownedDrive(t, inst)
		s.Active = false
		require.NoError(t, couchdb.UpdateDoc(inst, s))
		before := time.Now().UTC()
		states, err := describeOf(t, inst, s.SID)
		require.NoError(t, err)
		require.Len(t, states, 1)
		require.True(t, states[0].Ended)
		require.Empty(t, states[0].Members)
		require.False(t, states[0].At.Before(before))
		require.False(t, states[0].OrgDrive)
		requireEndedOwner(t, inst, "alice@example.com", states[0])

		// The side services know the owner by the email the live states of
		// the drive told, the one it keeps, not the email of the instance now.
		inst.Email = "alice.new@example.com"
		require.NoError(t, instance.Update(inst))
		states, err = describeOf(t, inst, s.SID)
		require.NoError(t, err)
		requireEndedOwner(t, inst, "alice@example.com", states[0])

		slug, _ := inst.SlugAndDomain()
		inst.OrgID = slug
		require.NoError(t, instance.Update(inst))
		states, err = describeOf(t, inst, s.SID)
		require.NoError(t, err)
		require.True(t, states[0].Ended)
		require.True(t, states[0].OrgDrive, "the drive of an organization says so when it ends")
		require.Nil(t, states[0].Owner, "an organization is no person to keep the documents")
		require.Empty(t, states[0].Members)
	})

	// The member limit bounds the list of a live drive only: an ended drive
	// lists no member, and its state must reach the side services.
	t.Run("revoked with more members than the limit", func(t *testing.T) {
		inst := pointerInstance(t)
		withPointerSenders(t)
		s, root := ownedDrive(t, inst)
		pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc")
		conf := config.GetConfig()
		original := conf.Contexts
		t.Cleanup(func() { conf.Contexts = original })
		conf.Contexts = map[string]interface{}{config.DefaultInstanceContext: map[string]interface{}{"max_members_per_sharing": 1.0}}
		require.Greater(t, len(s.Members), 1)
		_, err := describeOf(t, inst, s.SID)
		require.ErrorContains(t, err, "member limit", "the live drive is over the limit")

		s.Active = false
		require.NoError(t, couchdb.UpdateDoc(inst, s))
		states, err := describeOf(t, inst, s.SID)
		require.NoError(t, err)
		require.Len(t, states, 1)
		require.True(t, states[0].Ended)
		require.Empty(t, states[0].Members)
	})

	for name, end := range map[string]func(*instance.Instance, *sharing.Sharing, *vfs.DirDoc) error{
		"revoked and deleted": func(inst *instance.Instance, s *sharing.Sharing, _ *vfs.DirDoc) error { return s.Revoke(inst) },
		"its root in the trash": func(inst *instance.Instance, _ *sharing.Sharing, root *vfs.DirDoc) error {
			_, err := vfs.TrashDir(inst.VFS(), root)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			inst := pointerInstance(t)
			withPointerSenders(t)
			// Once the drive is deleted, the email of the owner is the one of her settings.
			doc, err := inst.SettingsDocument()
			require.NoError(t, err)
			doc.M["email"] = "alice@example.com"
			require.NoError(t, couchdb.UpdateDoc(inst, doc))
			s, root := driveLeftByItsPointer(t, inst, "/Team")
			before := time.Now().UTC()
			require.NoError(t, end(inst, s, root))
			after := time.Now().UTC()
			_, err = sharing.FindSharing(inst, s.SID)
			require.True(t, couchdb.IsNotFoundError(err), "deleted")

			states, err := describeOf(t, inst, s.SID)
			require.NoError(t, err)
			require.Len(t, states, 1)
			require.True(t, states[0].Ended)
			require.Empty(t, states[0].Members)
			require.False(t, states[0].At.Before(before))
			require.False(t, states[0].At.After(after), "dated when it ended, not when asked")
			requireEndedOwner(t, inst, "alice@example.com", states[0])
		})
	}

	// The drive of an organization with no reference is deleted once its root
	// is in the trash, out of the revocation: it keeps the time it ended too,
	// and tells no owner.
	t.Run("the root of an organization drive in the trash", func(t *testing.T) {
		inst := pointerInstance(t)
		withPointerSenders(t)
		s, root := driveLeftByItsPointer(t, inst, "/Org")
		slug, _ := inst.SlugAndDomain()
		inst.OrgID = slug
		require.NoError(t, instance.Update(inst))
		s.OrgDrive = true
		require.NoError(t, couchdb.UpdateDoc(inst, s))
		before := time.Now().UTC()
		_, err := vfs.TrashDir(inst.VFS(), root)
		require.NoError(t, err)
		_, err = sharing.FindSharing(inst, s.SID)
		require.True(t, couchdb.IsNotFoundError(err), "deleted")

		states, err := describeOf(t, inst, s.SID)
		require.NoError(t, err)
		require.Len(t, states, 1)
		require.True(t, states[0].Ended)
		require.False(t, states[0].At.Before(before))
		require.True(t, states[0].OrgDrive)
		require.Nil(t, states[0].Owner)
		require.Empty(t, states[0].Members)
	})

	// Without the time it ended, the drive is not deleted: kept revoked, it
	// still tells it ended.
	t.Run("the time it ended cannot be kept", func(t *testing.T) {
		inst := pointerInstance(t)
		withPointerSenders(t)
		s, _ := driveLeftByItsPointer(t, inst, "/Team")
		write := sharing.WriteDriveEnded
		sharing.WriteDriveEnded = func(*instance.Instance, *sharing.Sharing, time.Time) error { return errors.New("couchdb is down") }
		t.Cleanup(func() { sharing.WriteDriveEnded = write })
		require.Error(t, s.Revoke(inst))
		kept, err := sharing.FindSharing(inst, s.SID)
		require.NoError(t, err)
		require.False(t, kept.Active)
		sharing.WriteDriveEnded = write
		states, err := describeOf(t, inst, s.SID)
		require.NoError(t, err)
		require.True(t, states[0].Ended)
	})

	// Only the owner may tell a drive ended: a member's copy, revoked or
	// missing, and a drive never seen say nothing.
	t.Run("not the owner", func(t *testing.T) {
		inst := pointerInstance(t)
		withPointerSenders(t)
		member := &sharing.Sharing{Owner: false, Active: false, Drive: true}
		require.NoError(t, couchdb.CreateDoc(inst, member))
		_, err := describeOf(t, inst, member.SID)
		require.ErrorIs(t, err, rabbitmq.ErrMalformed)
		_, err = describeOf(t, inst, "never-seen")
		require.ErrorIs(t, err, rabbitmq.ErrMalformed)
	})

	t.Run("a moved instance", func(t *testing.T) {
		inst := pointerInstance(t)
		withPointerSenders(t)
		s, _ := ownedDrive(t, inst)
		s.Active = false
		require.NoError(t, couchdb.UpdateDoc(inst, s))
		inst.Moved = true
		require.NoError(t, instance.Update(inst))
		t.Cleanup(func() { inst.Moved = false; _ = instance.Update(inst) })
		_, err := describeOf(t, inst, s.SID)
		require.ErrorIs(t, err, rabbitmq.ErrMalformed)
	})
}
