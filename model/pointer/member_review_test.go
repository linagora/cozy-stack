package pointer

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/client/auth"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/stretchr/testify/require"
)

func withPointerSenders(t *testing.T) {
	t.Helper()
	conf := config.GetConfig()
	senders := conf.PointerSenders
	conf.PointerSenders = []config.PointerSender{testSenderConfig}
	t.Cleanup(func() { conf.PointerSenders = senders })
}

// A drive with a pointer, whose members have credentials.
func drivePointerSharing(t *testing.T) (*instance.Instance, *sharing.Sharing, func() []eventMessage) {
	t.Helper()
	inst := pointerInstance(t)
	withPointerSenders(t)
	s, root := ownedDrive(t, inst)
	pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc")
	s.Credentials = make([]sharing.Credentials, len(s.Members)-1)
	for i := range s.Credentials {
		s.Credentials[i].AccessToken = &auth.AccessToken{}
	}
	require.NoError(t, couchdb.UpdateDoc(inst, s))
	return inst, s, func() []eventMessage { return memberEvents(t, inst) }
}

func TestAMemberAlreadyReadOnlyTellsNothing(t *testing.T) {
	inst, s, events := drivePointerSharing(t)

	require.True(t, s.Members[1].ReadOnly)
	require.NoError(t, s.AddReadOnlyFlag(inst, 1))
	require.Empty(t, events(), "the right of Bob did not change")
}

func TestAnInviteeRevokedBeforeAcceptingTellsNothing(t *testing.T) {
	inst, s, events := drivePointerSharing(t)

	require.Equal(t, sharing.MemberStatusMailNotSent, s.Members[2].Status)
	require.NoError(t, s.RevokeMember(inst, 2))
	require.Empty(t, events(), "Carol was never given the documents")
}

func TestAnAddressChangeTellsTheNewInstance(t *testing.T) {
	inst, s, events := drivePointerSharing(t)

	require.NoError(t, s.ChangeMemberAddress(inst, &s.Members[1], sharing.APIMoved{NewInstance: "https://bob.moved.example.net"}))
	got := events()
	require.Len(t, got, 1)
	require.Equal(t, rabbitmq.RoutingKeyDriveMemberUpdated, got[0].Type)
	require.Equal(t, "https://bob.moved.example.net", got[0].Member.Member)
	require.Equal(t, "bob@example.com", got[0].Member.Email)
}

// published runs what the job does for each member event pushed so far.
func published(t *testing.T, inst *instance.Instance) (pushed, sent int) {
	t.Helper()
	pub := &fakePublisher{}
	events := memberEvents(t, inst)
	for i := range events {
		_, err := publishEvent(context.Background(), pub, inst, &events[i])
		require.NoError(t, err)
	}
	return len(events), len(pub.requests)
}

func teamDrive(t *testing.T, inst *instance.Instance, root string, members ...sharing.Member) *sharing.Sharing {
	t.Helper()
	all := append([]sharing.Member{{Status: sharing.MemberStatusOwner, Instance: inst.PageURL("", nil), Email: "alice@example.com"}}, members...)
	s := &sharing.Sharing{Drive: true, Owner: true, Active: true, Description: "Team", Members: all,
		Credentials: make([]sharing.Credentials, len(members)),
		Rules:       []sharing.Rule{{Title: "Team", DocType: consts.Files, Values: []string{root}}}}
	_, err := s.Create(inst)
	require.NoError(t, err)
	return s
}

var (
	bobReady  = sharing.Member{Status: sharing.MemberStatusReady, Instance: "https://bob.example.net", Email: "bob@example.com"}
	erinReady = sharing.Member{Status: sharing.MemberStatusReady, Instance: "https://erin.example.net", Email: "erin@example.com"}
	carolInv  = sharing.Member{Status: sharing.MemberStatusPendingInvitation, Email: "carol@example.com"}
)

// The whole drive, or its last recipient, goes in the same operation as the
// removals: each member who had accepted is still told removed.
func TestTheRemovalsOfADriveThatGoesArePublished(t *testing.T) {
	for _, how := range []string{"trash of the root folder", "revoke by the owner", "one member of two",
		"last member revoked", "last member leaves"} {
		t.Run(how, func(t *testing.T) {
			inst := pointerInstance(t)
			withPointerSenders(t)
			require.NoError(t, deliver(batchOf(ensureAt(inst, "other", "Other.docs-note", time.Now().Add(-time.Hour).UTC()))))
			root, err := vfs.Mkdir(inst.VFS(), "/Team", nil)
			require.NoError(t, err)
			members := []sharing.Member{bobReady, erinReady}
			if strings.HasPrefix(how, "last") {
				members = []sharing.Member{bobReady, carolInv}
			}
			s := teamDrive(t, inst, root.ID(), members...)
			pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc")
			want := 2
			switch how {
			case "trash of the root folder":
				fresh, err := inst.VFS().DirByID(root.ID())
				require.NoError(t, err)
				_, err = vfs.TrashDir(inst.VFS(), fresh)
				require.NoError(t, err)
			case "revoke by the owner":
				require.NoError(t, s.Revoke(inst))
			case "one member of two":
				require.NoError(t, s.RevokeMember(inst, 1))
				want = 1
			case "last member revoked":
				require.NoError(t, s.RevokeMember(inst, 2))
				require.NoError(t, s.RevokeMember(inst, 1))
				want = 1
			case "last member leaves":
				require.NoError(t, s.RevokeMember(inst, 2))
				require.NoError(t, s.RevokeRecipientByNotification(inst, &s.Members[1]))
				want = 1
			}
			pushed, sent := published(t, inst)
			require.Equal(t, want, pushed, "each member who had accepted, and only them")
			require.Equal(t, want, sent, "each member who had accepted is told removed")
		})
	}
}
