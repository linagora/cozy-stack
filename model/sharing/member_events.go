package sharing

import (
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/config/config"
)

// MemberChange is what happens to a member of a sharing, for the events of
// the members of a shared drive.
type MemberChange string

const (
	MemberAdded   MemberChange = "added"
	MemberUpdated MemberChange = "updated"
	MemberRemoved MemberChange = "removed"
)

// OnDriveMemberChange is called by the owner of a shared drive that holds
// pointers, once a change of a ready member is saved. The package of the
// pointers sets it: it publishes the change for the side services. A failure
// there never fails the sharing. at is when the change was saved: the side
// service orders the changes of a member by it.
var OnDriveMemberChange func(inst *instance.Instance, s *Sharing, change MemberChange, m Member, at time.Time)

// OnDriveCreated is called by the owner of a shared drive once it is saved. The
// package of the pointers sets it: it tells the side services that follow every
// drive. A failure there never fails the sharing.
var OnDriveCreated func(inst *instance.Instance, s *Sharing, at time.Time)

// OnDriveRemoved is called by the owner of a shared drive once it stops being
// active for everyone, whether its document is deleted afterwards or kept. The
// package of the pointers sets it, as for OnDriveCreated.
var OnDriveRemoved func(inst *instance.Instance, s *Sharing, at time.Time)

// RevokedByTrash tells if the drive stops being active because its root has
// just gone to the trash, or been destroyed.
func (s *Sharing) RevokedByTrash() bool { return s.revokedByTrash }

// OnDriveRenamed is called by the owner of an active shared drive once its
// name is changed, as for OnDriveCreated.
var OnDriveRenamed func(inst *instance.Instance, s *Sharing, at time.Time)

// NotifyDriveRemoved tells that the drive has just become inactive. The caller
// is the one that switches Active from true to false, so that the removal is
// told once.
func (s *Sharing) NotifyDriveRemoved(inst *instance.Instance) {
	if s.Owner && s.Drive && OnDriveRemoved != nil {
		OnDriveRemoved(inst, s, time.Now().UTC())
	}
}

// DriveHoldsPointers tells if the changes of the members of a drive are
// published: it holds a pointer of a side service, or the events of every
// drive are on. The package of the pointers sets it.
var DriveHoldsPointers func(inst *instance.Instance, s *Sharing) (bool, error)

// driveMemberChanged tells the change of a member who has accepted. An
// invitee has been given nothing yet: her e-mail stays off the bus.
func (s *Sharing) driveMemberChanged(inst *instance.Instance, change MemberChange, m *Member) {
	at := time.Now().UTC()
	if m.Status == MemberStatusReady && s.publishesMemberChanges(inst) {
		OnDriveMemberChange(inst, s, change, *m, at)
	}
}

// driveMemberRemoved tells the revocation of a member who had accepted: her
// status is revoked by then, so the caller reads it before.
func (s *Sharing) driveMemberRemoved(inst *instance.Instance, m *Member, wasReady bool) {
	at := time.Now().UTC()
	if wasReady && s.publishesMemberChanges(inst) {
		OnDriveMemberChange(inst, s, MemberRemoved, *m, at)
	}
}

// publishesMemberChanges tells if the changes of the members of the drive are
// published: pointers.member_events is on and the drive holds a pointer of a
// side service, or pointers.drive_events is on. That is read once for the sharing in memory, before the
// operation deletes the drive. When it cannot be read, the change is
// published: a lost removal would leave the member her access.
func (s *Sharing) publishesMemberChanges(inst *instance.Instance) bool {
	conf := config.GetConfig()
	if !s.Owner || !s.Drive || OnDriveMemberChange == nil || !(conf.PointerMemberEvents || conf.PointerDriveEvents) {
		return false
	}
	if s.holdsPointers == nil {
		holds := true
		if DriveHoldsPointers != nil {
			if h, err := DriveHoldsPointers(inst, s); err != nil {
				inst.Logger().WithNamespace("sharing").
					Warnf("Cannot tell if drive %s holds pointers: %s", s.SID, err)
			} else {
				holds = h
			}
		}
		s.holdsPointers = &holds
	}
	return *s.holdsPointers
}
