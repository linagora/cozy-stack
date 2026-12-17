package pointer

import (
	"errors"
	"fmt"
	"path"
	"slices"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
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
	if err := checkDirectoryDriveRoot(drive, rootID); err != nil {
		return err
	}
	access, err := drive.AccessForDriveRecipient(recipient)
	if err != nil {
		return err
	}
	if !access.Can(permission.GET) {
		return sharing.ErrMemberNotFound
	}

	dirs, err := driveDestinationAncestry(vfs.NewCouchdbIndexer(owner), dirID)
	if err != nil {
		return err
	}
	root := slices.IndexFunc(dirs, func(d *vfs.DirDoc) bool { return d.ID() == rootID })
	ref := couchdb.DocReference{Type: consts.Sharings, ID: driveID}
	if root < 0 || !slices.Contains(dirs[root].ReferencedBy, ref) {
		return errInvalidDriveDestination
	}

	// Only grants from this drive or a drive rooted strictly below it can
	// authorize this placement. An enclosing drive or a classic share cannot.
	writable := access.Can(permission.POST)
	for _, dir := range dirs[:root] {
		nestedWrite, err := nestedDriveGrantsWrite(owner, recipient, dir)
		if err != nil {
			return err
		}
		writable = writable || nestedWrite
	}
	if !writable {
		return errDriveDestinationReadOnly
	}
	return nil
}

func checkDirectoryDriveRoot(drive *sharing.Sharing, rootID string) error {
	rule := drive.FirstFilesRule()
	if !drive.HasDirectoryDriveRoot() || rule == nil || !rule.FilesByID() || len(rule.Values) != 1 {
		return errInvalidDriveDestination
	}
	id, err := drive.DriveRootID()
	if err != nil || id != rootID {
		return errInvalidDriveDestination
	}
	return nil
}

func nestedDriveGrantsWrite(owner, recipient *instance.Instance, dir *vfs.DirDoc) (bool, error) {
	var writable bool
	for _, ref := range dir.ReferencedBy {
		if ref.Type != consts.Sharings {
			continue
		}
		s, err := sharing.FindSharing(owner, ref.ID)
		if err != nil {
			var ce *couchdb.Error
			if errors.As(err, &ce) && ce.Name == "not_found" && (ce.Reason == "missing" || ce.Reason == "deleted") {
				continue
			}
			return false, fmt.Errorf("load nested destination sharing: %w", err)
		}
		if !s.Active || !s.Drive || !s.Owner {
			continue
		}
		// Reverse references may point to a drive rooted elsewhere.
		if root, err := s.DriveRootID(); err == nil && root != dir.ID() {
			continue
		}
		if err := checkDirectoryDriveRoot(s, dir.ID()); err != nil {
			return false, err
		}
		access, err := s.AccessForDriveRecipient(recipient)
		if err != nil {
			return false, err
		}
		writable = writable || access.Can(permission.POST)
	}
	return writable, nil
}

// The full chain matters even after the drive root is found: that root may
// itself have been moved to the trash, or have a missing parent.
func driveDestinationAncestry(index vfs.Indexer, dirID string) ([]*vfs.DirDoc, error) {
	var dirs []*vfs.DirDoc
	seen := make(map[string]bool)
	var child *vfs.DirDoc
	for id := dirID; ; {
		switch id {
		case consts.TrashDirID:
			return nil, sharing.ErrTrashedFile
		case "", consts.SharedWithMeDirID, consts.NoLongerSharedDirID:
			return nil, errInvalidDriveDestination
		}
		if seen[id] {
			return nil, vfs.ErrIllegalPath
		}
		seen[id] = true
		dir, err := index.DirByID(id)
		if err != nil {
			return nil, fmt.Errorf("load destination directory ancestry: %w", err)
		}
		if dir.RestorePath != "" || vfs.IsInTrash(dir.Fullpath) {
			return nil, sharing.ErrTrashedFile
		}
		if child != nil && (vfs.CheckFileName(child.DocName) != nil || child.Fullpath != path.Join(dir.Fullpath, child.DocName)) {
			return nil, vfs.ErrIllegalPath
		}
		dirs = append(dirs, dir)
		if id == consts.RootDirID {
			if dir.Fullpath != "/" || dir.DirID != "" {
				return nil, vfs.ErrIllegalPath
			}
			return dirs, nil
		}
		child, id = dir, dir.DirID
	}
}
