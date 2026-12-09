package sharing

import "github.com/cozy/cozy-stack/model/instance"

// sharingMode is what a shared drive and a synchronized share do differently.
// The protocol (members, invitations, credentials, calls between the stacks)
// is the same for both, and stays in the methods of Sharing, which call the
// mode for their local part. See docs/adr/013-adr-sharing-mode-boundary.md.
type sharingMode interface {
	// setupRecipient prepares the instance of a recipient that accepts the
	// sharing, or that gets back its write access. It takes the lock of the
	// sharing itself.
	setupRecipient(inst *instance.Instance, s *Sharing) error
	// setupMember is called on the owner when a member has accepted. It is
	// run in a goroutine, and logs its errors. Setup holds the lock of the
	// sharing when it calls it.
	setupMember(inst *instance.Instance, s *Sharing, m *Member)
	// cleanupMember is called on the owner for a member that is revoked,
	// before its status and credentials are cleared.
	cleanupMember(inst *instance.Instance, s *Sharing, m *Member, c *Credentials) error
	// revocationToken gives the token to tell a member, or the owner, that
	// the sharing is revoked for a member.
	revocationToken(inst *instance.Instance, s *Sharing, m *Member, c *Credentials) (string, error)
	// cleanupSharing is called on the owner when a recipient has left: it
	// saves the sharing, and closes it if nobody is left.
	cleanupSharing(inst *instance.Instance, s *Sharing) error
	// cleanupRecipient is called on a recipient that the owner has revoked,
	// before the sharing is saved as revoked. It tells if it has cleared the
	// shortcut ID of the sharing, which the caller has then to save.
	cleanupRecipient(inst *instance.Instance, s *Sharing) (shortcutCleared bool, err error)
	// cleanupRecipientFiles is called on a recipient that leaves the
	// sharing, except when its directory is already in the trash. It logs
	// its errors.
	cleanupRecipientFiles(inst *instance.Instance, s *Sharing)
	// check looks for the inconsistencies of a sharing, for CheckSharings.
	check(inst *instance.Instance, s *Sharing, skipFSConsistency bool) ([]map[string]interface{}, error)
}

// mode picks the mode of a sharing from its drive field, which never changes.
func (s *Sharing) mode() sharingMode {
	if s.Drive {
		return driveMode{}
	}
	return syncMode{}
}

// syncMode is a synchronized share: the documents are copied to each member,
// and kept in sync with triggers, sequence numbers and io.cozy.shared.
type syncMode struct{}

// driveMode is a shared drive: the files stay on the owner's instance, and a
// recipient has a shortcut and a drive token to reach them.
type driveMode struct{}

// hasReadyMember tells if a member has accepted the sharing.
func (s *Sharing) hasReadyMember() bool {
	for _, m := range s.Members {
		if m.Status == MemberStatusReady {
			return true
		}
	}
	return false
}
