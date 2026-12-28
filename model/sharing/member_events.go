package sharing

import (
	"net/url"
	"slices"
	"strings"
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

// DriveHoldsPointers tells if a drive holds a pointer of a side service. For
// a removal, the app of the pointers may be gone from the instance: the
// pointers count all the same. The package of the pointers sets it.
var DriveHoldsPointers func(inst *instance.Instance, s *Sharing, removal bool) (bool, error)

// driveMemberChanged tells the change of a member who has accepted. An
// invitee has been given nothing yet: her e-mail stays off the bus.
func (s *Sharing) driveMemberChanged(inst *instance.Instance, change MemberChange, m *Member) {
	at := time.Now().UTC()
	if m.Status == MemberStatusReady && s.publishesMemberChanges(inst, false) {
		OnDriveMemberChange(inst, s, change, s.driveMemberRight(*m), at)
	}
}

// driveMemberRemoved tells the revocation of a member who had accepted: her
// status is revoked by then, so the caller reads it before. Another ready
// entry of the same person keeps her access: she is told updated, with the
// right left.
func (s *Sharing) driveMemberRemoved(inst *instance.Instance, m *Member, wasReady bool) {
	at := time.Now().UTC()
	if !wasReady || !s.publishesMemberChanges(inst, true) {
		return
	}
	if s.HasReadyMember(DriveMemberKey(m)) {
		told := s.driveMemberRight(*m)
		told.Status = MemberStatusReady
		OnDriveMemberChange(inst, s, MemberUpdated, told, at)
		return
	}
	OnDriveMemberChange(inst, s, MemberRemoved, *m, at)
}

// driveMemberRight is m with the right the side services give her person:
// writing if one of her ready entries may write.
func (s *Sharing) driveMemberRight(m Member) Member {
	key := DriveMemberKey(&m)
	for _, o := range s.Members {
		if o.Status == MemberStatusReady && DriveMemberKey(&o) == key {
			m.ReadOnly = o.ReadOnly
			if !o.ReadOnly {
				return m
			}
		}
	}
	return m
}

// DriveMemberKey names the person of a member for the side services: her
// instance, or her e-mail while she has none.
func DriveMemberKey(m *Member) string {
	if m.Instance == "" {
		return strings.ToLower(m.Email)
	}
	if u, err := url.Parse(m.Instance); err == nil && u.Host != "" {
		return strings.ToLower(u.Host)
	}
	return strings.ToLower(m.Instance)
}

// HasReadyMember tells if a ready member of the sharing has the key.
func (s *Sharing) HasReadyMember(key string) bool {
	return slices.ContainsFunc(s.Members, func(m Member) bool {
		return m.Status == MemberStatusReady && DriveMemberKey(&m) == key
	})
}

// publishesMemberChanges tells if the changes of the members of the drive are
// published: pointers.member_events is on, and the drive holds a pointer of
// a side service. That is read once for the sharing in memory, before the
// operation deletes the drive. When it cannot be read, the change is
// published: a lost removal would leave the member her access.
func (s *Sharing) publishesMemberChanges(inst *instance.Instance, removal bool) bool {
	if !s.Owner || !s.Drive || OnDriveMemberChange == nil || !config.GetConfig().PointerMemberEvents {
		return false
	}
	cached := &s.holdsPointers
	if removal {
		cached = &s.holdsPointersForRemovals
	}
	if *cached == nil {
		holds := true
		if DriveHoldsPointers != nil {
			if h, err := DriveHoldsPointers(inst, s, removal); err != nil {
				inst.Logger().WithNamespace("sharing").
					Warnf("Cannot tell if drive %s holds pointers: %s", s.SID, err)
			} else {
				holds = h
			}
		}
		*cached = &holds
	}
	return **cached
}
