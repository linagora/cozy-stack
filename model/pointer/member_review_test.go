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
	"github.com/stretchr/testify/require"
)

func withPointerSenders(t *testing.T) {
	t.Helper()
	conf := config.GetConfig()
	senders, events := conf.PointerSenders, conf.PointerMemberEvents
	conf.PointerSenders = []config.PointerSender{testSenderConfig}
	conf.PointerMemberEvents = true
	t.Cleanup(func() { conf.PointerSenders, conf.PointerMemberEvents = senders, events })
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
				// Through the call of the route, which deletes the drive.
				require.NoError(t, s.RevokeRecipient(inst, 2))
				require.NoError(t, s.RevokeRecipient(inst, 1))
				_, err := sharing.FindSharing(inst, s.SID)
				require.True(t, couchdb.IsNotFoundError(err), "the drive is gone")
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

// R6: an instance made of its prefix and domain only, which cannot be loaded
// again, is not scanned: its VFS is not set up.
func TestThePointersOfADriveAreNotReadOnAPartialInstance(t *testing.T) {
	inst := pointerInstance(t)
	withPointerSenders(t)
	s, _ := ownedDrive(t, inst)
	partial := &instance.Instance{Domain: "gone.example.net", Prefix: inst.Prefix}
	require.NotPanics(t, func() {
		_, err := driveHoldsPointers(partial, s, false)
		require.Error(t, err)
	})
}

// The owner no longer has the app of the pointers of the drive: a member
// added is not told, a member removed is, as the side service gave her the
// documents.
func TestARemovalIsToldWithoutTheAppOfThePointers(t *testing.T) {
	inst := pointerInstance(t)
	withPointerSenders(t)
	s, root := ownedDrive(t, inst)
	pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc")
	app := couchdb.JSONDoc{Type: consts.Apps}
	require.NoError(t, couchdb.GetDoc(inst, consts.Apps, consts.Apps+"/docsng", &app))
	app.Type = consts.Apps
	require.NoError(t, couchdb.DeleteDoc(inst, &app))

	holds, err := driveHoldsPointers(inst, s, false)
	require.NoError(t, err)
	require.False(t, holds, "an addition needs the app")
	holds, err = driveHoldsPointers(inst, s, true)
	require.NoError(t, err)
	require.True(t, holds, "a removal does not")
}

// The trash of a drive root revokes the drive under the lock of the VFS:
// the read of the pointers of the drive, a pointer already in a trashed
// folder included, must not wait on that lock.
func TestTheTrashOfADriveRootDoesNotLockTheVFS(t *testing.T) {
	inst := pointerInstance(t)
	withPointerSenders(t)
	fs := inst.VFS()
	old, err := vfs.Mkdir(fs, "/Old", nil)
	require.NoError(t, err)
	// Read before the pointer of the drive: the pointers are listed by document.
	pointerFile(t, inst, old.ID(), "Old.docs-note", "aaa-old")
	old, err = fs.DirByID(old.ID())
	require.NoError(t, err)
	_, err = vfs.TrashDir(fs, old)
	require.NoError(t, err)
	root, err := vfs.Mkdir(fs, "/Team", nil)
	require.NoError(t, err)
	s := teamDrive(t, inst, root.ID(), bobReady, erinReady)
	pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc")

	done := make(chan error, 1)
	go func() {
		fresh, err := fs.DirByID(root.ID())
		if err == nil {
			_, err = vfs.TrashDir(fs, fresh)
		}
		done <- err
	}()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(20 * time.Second):
		t.Fatal("the trash of the drive root is stuck on the lock of the VFS")
	}
	_, sent := published(t, inst)
	require.Equal(t, 2, sent)
	_ = s
}

// A drive no longer active when its members are revoked (an organization
// drive being removed) still tells them removed.
func TestTheMembersOfADriveBeingRemovedAreToldRemoved(t *testing.T) {
	inst := pointerInstance(t)
	withPointerSenders(t)
	root, err := vfs.Mkdir(inst.VFS(), "/Team", nil)
	require.NoError(t, err)
	s := teamDrive(t, inst, root.ID(), bobReady)
	pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc")
	s.Active = false
	require.NoError(t, couchdb.UpdateDoc(inst, s))

	require.NoError(t, s.Revoke(inst))
	_, sent := published(t, inst)
	require.Equal(t, 1, sent)
}
