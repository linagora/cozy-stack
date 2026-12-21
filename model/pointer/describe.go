package pointer

import (
	"errors"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

type driveState struct {
	sharingID        string
	instance         string
	name             string
	fileIDs          []string
	members          []driveStateMember
	membersTruncated bool
	at               time.Time
}

type driveStateMember struct {
	member   string
	email    string
	readOnly bool
	status   string
}

// readOwnedDriveState requires the caller to authorize the exact owner and
// sharing ID independently of the command body. Ownership is a scope check,
// not authorization. A nil state with no error means there is no owned drive.
func readOwnedDriveState(owner *instance.Instance, sharingID string, memberLimit int) (*driveState, error) {
	if owner == nil || owner.Domain == "" || sharingID == "" || memberLimit <= 0 {
		return nil, errors.New("drive state requires an owner, sharing ID and positive member limit")
	}
	// The snapshot must not be dated after a change made during the read.
	at := time.Now().UTC()
	s, err := sharing.FindSharing(owner, sharingID)
	if couchdb.IsNotFoundError(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !s.Drive || !s.Owner {
		return nil, nil
	}

	state := &driveState{
		sharingID: s.ID(),
		instance:  owner.Domain,
		name:      s.Description,
		fileIDs:   []string{},
		members:   make([]driveStateMember, 0, min(memberLimit, len(s.Members))),
		at:        at,
	}
	if rule := s.FirstFilesRule(); rule != nil {
		state.fileIDs = rule.Values
	}
	for i, m := range s.Members {
		// The owner of an organization drive is the organization, not a person.
		if i == 0 && owner.IsOrganizationInstance() {
			continue
		}
		email := m.Email
		if i == 0 && email == "" {
			email, _ = owner.SettingsEMail()
		}
		if m.Instance == "" && email == "" {
			continue
		}
		if len(state.members) == memberLimit {
			state.membersTruncated = true
			break
		}
		state.members = append(state.members, driveStateMember{member: m.Instance, email: email, readOnly: m.ReadOnly, status: m.Status})
	}
	return state, nil
}
