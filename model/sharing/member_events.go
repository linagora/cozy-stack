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

// TraceDriveMemberLoss writes, before an operation takes an access or a right
// away from a member of a drive, the durable trace of the change that will be
// told: it is told again until RabbitMQ confirms it. The operation fails when
// it fails, so a loss is never done untraced. The package of the pointers
// sets it.
var TraceDriveMemberLoss func(inst *instance.Instance, s *Sharing, change MemberChange, m Member, at time.Time) error

// driveMemberLoss is the change told when an entry of a drive loses its access
// or its writing: none when nothing is told.
type driveMemberLoss struct {
	change MemberChange
	told   Member
	at     time.Time
}

// traceDriveMemberLoss reads, before the entry at index is revoked or made
// read-only, what will be told, and traces it. Another ready entry of the same
// person keeps her access: she is told updated, with the right left.
func (s *Sharing) traceDriveMemberLoss(inst *instance.Instance, index int, revoked bool) (*driveMemberLoss, error) {
	if s.Members[index].Status != MemberStatusReady || !s.publishesMemberChanges(inst, true) {
		return nil, nil
	}
	after := &Sharing{Members: slices.Clone(s.Members)}
	m := &after.Members[index]
	loss := &driveMemberLoss{change: MemberUpdated, at: time.Now().UTC()}
	if revoked {
		m.Status = MemberStatusRevoked
	} else {
		m.ReadOnly = true
	}
	if revoked && !after.HasReadyMember(DriveMemberKey(m)) {
		loss.change, loss.told = MemberRemoved, *m
	} else {
		loss.told = after.driveMemberRight(*m)
		loss.told.Status = MemberStatusReady
	}
	if TraceDriveMemberLoss != nil {
		if err := TraceDriveMemberLoss(inst, s, loss.change, loss.told, loss.at); err != nil {
			return nil, err
		}
	}
	return loss, nil
}

// tellDriveMemberLoss tells a loss once the sharing is saved.
func (s *Sharing) tellDriveMemberLoss(inst *instance.Instance, loss *driveMemberLoss) {
	if loss != nil {
		OnDriveMemberChange(inst, s, loss.change, loss.told, loss.at)
	}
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

// HasWritingMember tells if a ready member of the sharing with the key writes.
func (s *Sharing) HasWritingMember(key string) bool {
	return slices.ContainsFunc(s.Members, func(m Member) bool {
		return m.Status == MemberStatusReady && !m.ReadOnly && DriveMemberKey(&m) == key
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
