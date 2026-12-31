package pointer

import (
	"testing"

	"github.com/cozy/cozy-stack/client/auth"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/stretchr/testify/require"
)

// removedEmails are the e-mails told removed from the drive.
func removedEmails(t *testing.T, inst *instance.Instance, sid string) []string {
	t.Helper()
	var emails []string
	for _, e := range memberEvents(t, inst) {
		if e.Type == rabbitmq.RoutingKeyDriveMemberRemoved && e.Member.SharingID == sid {
			emails = append(emails, e.Member.Email)
		}
	}
	return emails
}

// driveLeftByItsPointer is a drive of bob and erin whose only pointer left
// (with its folder, for another instance).
func driveLeftByItsPointer(t *testing.T, inst *instance.Instance, path string) (*sharing.Sharing, *vfs.DirDoc) {
	t.Helper()
	root, err := vfs.MkdirAll(inst.VFS(), path)
	require.NoError(t, err)
	s := teamDrive(t, inst, root.ID(), bobReady, erinReady)
	for i := range s.Credentials {
		s.Credentials[i].AccessToken = &auth.AccessToken{}
	}
	require.NoError(t, couchdb.UpdateDoc(inst, s))
	left := pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc-"+s.SID)
	require.NoError(t, inst.VFS().DestroyFile(left))
	root, err = inst.VFS().DirByID(root.ID())
	require.NoError(t, err)
	return s, root
}

// The side service gave the members of a drive its documents: once the
// pointers left the drive, a member who loses it is told removed all the same.
func TestARemovalIsToldAfterThePointersLeftTheDrive(t *testing.T) {
	both := []string{"bob@example.com", "erin@example.com"}

	t.Run("a member is removed", func(t *testing.T) {
		inst := pointerInstance(t)
		withPointerSenders(t)
		s, _ := driveLeftByItsPointer(t, inst, "/Team")
		require.NoError(t, s.RevokeRecipient(inst, 1))
		require.Equal(t, []string{"bob@example.com"}, removedEmails(t, inst, s.SID))
	})

	t.Run("a member loses the writing", func(t *testing.T) {
		inst := pointerInstance(t)
		withPointerSenders(t)
		s, _ := driveLeftByItsPointer(t, inst, "/Team")
		// The instance of bob is not there: the trace written before the call
		// is what the loss would be told from.
		require.Error(t, s.AddReadOnlyFlag(inst, 1))
		require.NoError(t, couchdb.EnsureDBExist(inst, consts.PointerSyncs))
		require.Len(t, memberLosses(t, inst), 1)
	})

	t.Run("the drive is revoked", func(t *testing.T) {
		inst := pointerInstance(t)
		withPointerSenders(t)
		s, _ := driveLeftByItsPointer(t, inst, "/Team")
		require.NoError(t, s.Revoke(inst))
		require.ElementsMatch(t, both, removedEmails(t, inst, s.SID))
	})

	t.Run("the root is in the trash", func(t *testing.T) {
		inst := pointerInstance(t)
		withPointerSenders(t)
		s, root := driveLeftByItsPointer(t, inst, "/Team")
		_, err := vfs.TrashDir(inst.VFS(), root)
		require.NoError(t, err)
		require.ElementsMatch(t, both, removedEmails(t, inst, s.SID))
	})

	// A folder holding a nested drive leaves for another instance: the move
	// takes its pointers out one by one, then destroys its folders, and the
	// destruction of the root revokes the nested drive.
	t.Run("a nested drive goes with the folder", func(t *testing.T) {
		inst := pointerInstance(t)
		withPointerSenders(t)
		outerRoot, err := vfs.Mkdir(inst.VFS(), "/Team", nil)
		require.NoError(t, err)
		teamDrive(t, inst, outerRoot.ID(), bobReady)
		inner, innerRoot := driveLeftByItsPointer(t, inst, "/Team/Folder/Inner")
		folder, err := inst.VFS().DirByID(innerRoot.DirID)
		require.NoError(t, err)
		require.NoError(t, inst.VFS().DestroyDirAndContent(folder, inst.VFS().EnsureErased))
		require.ElementsMatch(t, both, removedEmails(t, inst, inner.SID))
	})
}
