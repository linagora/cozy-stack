package pointer

import (
	"errors"
	"fmt"
	"slices"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
)

var errInvalidDriveDestination = errors.New("invalid pointer drive destination")
var errDriveDestinationReadOnly = errors.New("pointer drive destination is not writable by the recipient")

// ValidateDriveDestination checks a recipient's current right to add a file to
// dirID in the exact directory drive identified by driveID and rootID. The
// caller must provide the owner instance and a trusted recipient identity,
// never an instance built from a command's member host. This read-only check
// is not an authorization to write later without revalidation.
func ValidateDriveDestination(owner, recipient *instance.Instance, driveID, rootID, dirID string) error {
	if owner == nil || owner.Domain == "" || recipient == nil || recipient.Domain == "" ||
		owner.DBPrefix() == recipient.DBPrefix() || owner.HasDomain(recipient.Domain) || recipient.HasDomain(owner.Domain) ||
		driveID == "" || rootID == "" || rootID == consts.RootDirID || dirID == "" {
		return errInvalidDriveDestination
	}
	drive, err := sharing.FindSharing(owner, driveID)
	if err != nil {
		return fmt.Errorf("load destination drive: %w", err)
	}
	if !drive.Drive {
		return sharing.ErrInvalidSharing
	}
	if err := checkDirectoryDriveRoot(drive, rootID); err != nil {
		return err
	}
	access, err := drive.AccessForRecipient(recipient)
	if err != nil {
		return err
	}
	if !access.Can(permission.GET) {
		return sharing.ErrMemberNotFound
	}

	dirs, err := sharing.DriveDirectoryAncestry(owner, dirID)
	if err != nil {
		return err
	}
	root := slices.IndexFunc(dirs, func(d *vfs.DirDoc) bool { return d.ID() == rootID })
	if root < 0 || !slices.Contains(dirs[root].ReferencedBy, drive.DocReference()) {
		return errInvalidDriveDestination
	}
	if access.Can(permission.POST) {
		return nil
	}

	// Other scopes can grant placement, never membership of the named drive.
	writable, err := additionalSharingGrantsWrite(owner, recipient, driveID, dirs)
	if err != nil {
		return err
	}
	if !writable {
		return errDriveDestinationReadOnly
	}
	return nil
}

func checkDirectoryDriveRoot(drive *sharing.Sharing, rootID string) error {
	rule := drive.FirstFilesRule()
	if !drive.HasDirectoryDriveRoot() || rule == nil || !rule.FilesByID() || len(rule.Values) != 1 || rule.Values[0] != rootID {
		return errInvalidDriveDestination
	}
	return nil
}

func additionalSharingGrantsWrite(owner, recipient *instance.Instance, driveID string, dirs []*vfs.DirDoc) (bool, error) {
	var ids []string
	rootsBySharing := make(map[string][]string)
	for _, dir := range dirs {
		for _, ref := range dir.ReferencedBy {
			if ref.ID == driveID || !sharing.IsSharingReference(ref) {
				continue
			}
			if _, ok := rootsBySharing[ref.ID]; !ok {
				ids = append(ids, ref.ID)
			}
			rootsBySharing[ref.ID] = append(rootsBySharing[ref.ID], dir.ID())
		}
	}
	if len(ids) == 0 {
		return false, nil
	}
	sharings, err := sharing.FindSharings(owner, ids)
	if err != nil {
		return false, fmt.Errorf("load destination sharings: %w", err)
	}
	var writable bool
	for _, s := range sharings {
		if s == nil || !s.Active || !s.Owner || s.EffectiveAccessMode() != sharing.AccessModeAdditive {
			continue
		}
		// A reverse reference can be misplaced or also appear on the true root.
		roots := rootsBySharing[s.ID()]
		if s.Drive {
			rootID, err := s.DriveRootID()
			if err == nil && !slices.Contains(roots, rootID) {
				continue
			}
			if err := checkDirectoryDriveRoot(s, rootID); err != nil {
				return false, err
			}
		} else if !referencesSharedFolder(s, roots) {
			continue
		}
		access, err := s.AccessForRecipient(recipient)
		if err != nil {
			return false, err
		}
		writable = writable || access.Can(permission.POST)
	}
	return writable, nil
}

func referencesSharedFolder(s *sharing.Sharing, roots []string) bool {
	for _, rule := range s.Rules {
		if rule.Local || !rule.FilesByID() {
			continue
		}
		for _, id := range rule.Values {
			if slices.Contains(roots, id) {
				return true
			}
		}
	}
	return false
}
