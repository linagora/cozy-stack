package sharing

import (
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

// cleanupMember tells a member that has accepted the sharing that it is
// revoked, and deletes its OAuth client. There is no need to contact a
// member that is not ready.
func (syncMode) cleanupMember(inst *instance.Instance, s *Sharing, m *Member, c *Credentials) error {
	if m.Status != MemberStatusReady {
		return nil
	}
	if err := s.NotifyMemberRevocation(inst, m, c); err != nil {
		inst.Logger().WithNamespace("sharing").
			Warnf("Error on revocation notification: %s", err)
	}
	return DeleteOAuthClient(inst, m, c)
}

// cleanupMember tells a member that it is revoked, even if it has not
// accepted the drive yet, and deletes the OAuth client of a ready member.
func (driveMode) cleanupMember(inst *instance.Instance, s *Sharing, m *Member, c *Credentials) error {
	if err := s.NotifyMemberRevocation(inst, m, c); err != nil {
		inst.Logger().WithNamespace("sharing").
			Warnf("Error on revocation notification: %s", err)
	}
	if m.Status != MemberStatusReady {
		return nil
	}
	return DeleteOAuthClient(inst, m, c)
}

// revocationToken is the access token of the replicator.
func (syncMode) revocationToken(inst *instance.Instance, s *Sharing, m *Member, c *Credentials) (string, error) {
	if c.Client == nil || c.AccessToken == nil {
		return "", ErrNoOAuthClient
	}
	return c.AccessToken.AccessToken, nil
}

// revocationToken is the drive token for the owner, and the interact code of
// the member for a recipient.
func (driveMode) revocationToken(inst *instance.Instance, s *Sharing, m *Member, c *Credentials) (string, error) {
	if m.Status == MemberStatusOwner {
		if c == nil || c.DriveToken == "" {
			return "", ErrNoOAuthClient
		}
		return c.DriveToken, nil
	}
	return s.memberInteractCode(inst, m)
}

// cleanupSharing closes a synchronized share when no member is ready.
func (syncMode) cleanupSharing(inst *instance.Instance, s *Sharing) error {
	if s.hasReadyMember() {
		return couchdb.UpdateDoc(inst, s)
	}
	if err := s.RemoveTriggers(inst); err != nil {
		return err
	}
	if err := s.RemoveReferenceForSharing(inst, s.FirstFilesRule()); err != nil {
		return err
	}
	s.Active = false
	if err := couchdb.UpdateDoc(inst, s); err != nil {
		return err
	}
	return RemoveSharedRefs(inst, s.SID)
}

// cleanupSharing closes and deletes a drive when it has no recipient left,
// even one that has not accepted yet. An organization drive stays active.
func (driveMode) cleanupSharing(inst *instance.Instance, s *Sharing) error {
	if s.hasRemainingRecipients() || s.OrgDrive {
		return couchdb.UpdateDoc(inst, s)
	}
	if err := s.RemoveTriggers(inst); err != nil {
		return err
	}
	if err := RemoveSharedRefs(inst, s.SID); err != nil {
		return err
	}
	if err := s.RemoveReferenceForSharing(inst, s.FirstFilesRule()); err != nil {
		return err
	}
	if err := s.RevokeInteractPermissions(inst); err != nil {
		return err
	}
	wasActive := s.Active
	s.Active = false
	if err := couchdb.UpdateDoc(inst, s); err != nil {
		return err
	}
	// Before the mark: a retry finds the drive inactive, and tells nothing.
	if wasActive {
		s.NotifyDriveRemoved(inst)
	}
	if err := s.keepDriveEnded(inst, time.Now().UTC()); err != nil {
		return err
	}
	return s.deleteRevokedDriveSharing(inst)
}

// cleanupRecipient removes what the replicator needs, and the copy of the
// shared directory.
func (syncMode) cleanupRecipient(inst *instance.Instance, s *Sharing) (bool, error) {
	if err := DeleteOAuthClient(inst, &s.Members[0], &s.Credentials[0]); err != nil {
		return false, err
	}
	if err := s.RemoveTriggers(inst); err != nil {
		return false, err
	}
	if err := s.ClearLastSequenceNumbers(inst, &s.Members[0]); err != nil {
		return false, err
	}
	if err := s.FixRevokedNotes(inst); err != nil {
		inst.Logger().WithNamespace("sharing").
			Warnf("RevokeByNotification failed to fix notes for revoked sharing %s: %s", s.ID(), err)
	}
	if rule := s.FirstFilesRule(); rule != nil && rule.Mime == "" {
		if err := s.RemoveSharingDir(inst); err != nil {
			return false, err
		}
	}
	if err := RemoveSharedRefs(inst, s.SID); err != nil {
		return false, err
	}
	if rule := s.FirstBitwardenOrganizationRule(); rule != nil && len(rule.Values) > 0 {
		if err := s.RemoveBitwardenOrganization(inst, rule.Values[0]); err != nil {
			return false, err
		}
	}
	return false, nil
}

// cleanupRecipient removes the shortcut to the drive.
func (driveMode) cleanupRecipient(inst *instance.Instance, s *Sharing) (bool, error) {
	oldShortcutID := s.ShortcutID
	if _, err := s.cleanShortcutID(inst); err != nil {
		inst.Logger().WithNamespace("sharing").
			Warnf("RevokeByNotification failed to clean the shortcut of %s: %s", s.ID(), err)
	}
	return oldShortcutID != "" && s.ShortcutID == "", nil
}

// cleanupRecipientFiles gives back the notes to the recipient, and removes
// the copy of the shared directory.
func (syncMode) cleanupRecipientFiles(inst *instance.Instance, s *Sharing) {
	if err := s.FixRevokedNotes(inst); err != nil {
		inst.Logger().WithNamespace("sharing").
			Warnf("RevokeRecipientBySelf failed to fix notes for revoked sharing %s: %s", s.ID(), err)
	}

	if rule := s.FirstFilesRule(); rule != nil && rule.Mime == "" {
		if err := s.RemoveSharingDir(inst); err != nil {
			inst.Logger().WithNamespace("sharing").
				Warnf("RevokeRecipientBySelf failed to delete dir %s: %s", s.ID(), err)
		}
	}
}

// cleanupRecipientFiles removes the shortcut to the drive. The recipient has
// no local copy of it: looking for the sharing dir would create one.
func (driveMode) cleanupRecipientFiles(inst *instance.Instance, s *Sharing) {
	if _, err := s.cleanShortcutID(inst); err != nil {
		inst.Logger().WithNamespace("sharing").
			Warnf("RevokeRecipientBySelf failed to clean the shortcut of %s: %s", s.ID(), err)
	}
}
