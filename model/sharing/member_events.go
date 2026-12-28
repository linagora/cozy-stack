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

// driveMemberChanged tells what changes for the side services once the entry
// m has accepted, or got the writing. An invitee has been given nothing yet:
// her e-mail stays off the bus.
func (s *Sharing) driveMemberChanged(inst *instance.Instance, change MemberChange, m *Member) {
	at := time.Now().UTC()
	if m.Status != MemberStatusReady || !s.publishesMemberChanges(inst, false) {
		return
	}
	before := &Sharing{Members: slices.Clone(s.Members)}
	for i := range s.Members {
		if &s.Members[i] == m {
			if change == MemberAdded {
				before.Members[i].Status = MemberStatusPendingInvitation
			} else {
				before.Members[i].ReadOnly = true
			}
		}
	}
	for _, c := range driveMemberDiff(before.driveMemberRows(), s.driveMemberRows()) {
		OnDriveMemberChange(inst, s, c.change, c.told, at)
	}
}

// WriteDriveMemberTrace writes, before an operation takes an access or a right
// away from a member of a drive, the durable trace of the change that will be
// told: it is told again until RabbitMQ confirms it. The operation fails when
// it fails, so a loss is never done untraced. The package of the pointers
// sets it.
var WriteDriveMemberTrace func(inst *instance.Instance, s *Sharing, change MemberChange, m Member, at time.Time) error

// driveMemberLoss is what is told when an entry of a drive loses its access
// or its writing: none when nothing is told.
type driveMemberLoss struct {
	changes []driveMemberChange
	at      time.Time
}

type driveMemberChange struct {
	change MemberChange
	told   Member
}

// traceDriveMemberLoss reads, before the entry at index is revoked or made
// read-only, what the side services lose, and traces it. A revocation is told
// whatever the apps of the drive, a lowered right with the check of the apps.
func (s *Sharing) traceDriveMemberLoss(inst *instance.Instance, index int, revoked bool) (*driveMemberLoss, error) {
	if s.Members[index].Status != MemberStatusReady || !s.publishesMemberChanges(inst, revoked) {
		return nil, nil
	}
	after := &Sharing{Members: slices.Clone(s.Members)}
	if revoked {
		after.Members[index].Status = MemberStatusRevoked
	} else {
		after.Members[index].ReadOnly = true
	}
	loss := &driveMemberLoss{changes: driveMemberDiff(s.driveMemberRows(), after.driveMemberRows()), at: time.Now().UTC()}
	if WriteDriveMemberTrace != nil {
		for _, c := range loss.changes {
			if err := WriteDriveMemberTrace(inst, s, c.change, c.told, loss.at); err != nil {
				return nil, err
			}
		}
	}
	return loss, nil
}

// tellDriveMemberLoss tells a loss once the sharing is saved.
func (s *Sharing) tellDriveMemberLoss(inst *instance.Instance, loss *driveMemberLoss) {
	if loss == nil {
		return
	}
	for _, c := range loss.changes {
		OnDriveMemberChange(inst, s, c.change, c.told, loss.at)
	}
}

// driveMemberRow is what the side services keep for an e-mail of a drive, one
// per e-mail: told has the e-mail, and the instance and the right of the
// ready entry the row is read from.
type driveMemberRow struct {
	key   string
	told  Member
	ready bool // a ready entry has the e-mail
}

func driveRowKey(m *Member) string {
	if m.Email == "" {
		return "instance:" + DriveMemberKey(m)
	}
	return strings.ToLower(m.Email)
}

// driveMemberRows is the table of the side services for the drive: a row for
// the e-mail of each ready entry, and of each revoked entry whose person
// still has a ready one, so that no removal is told while she is in the
// drive. A row is read from a ready entry of the person of an entry with its
// e-mail, a ready one while there is one: a writing one, else one with the
// e-mail, else the first.
func (s *Sharing) driveMemberRows() []driveMemberRow {
	// The keys are read once per entry: a drive may have hundreds of members.
	keys := make([]string, len(s.Members))
	persons := make([]string, len(s.Members))
	for i := range s.Members {
		keys[i], persons[i] = driveRowKey(&s.Members[i]), DriveMemberKey(&s.Members[i])
	}
	var rows []driveMemberRow
	var links []int
	for i := range s.Members {
		x := &s.Members[i]
		key := keys[i]
		if (x.Status != MemberStatusReady && x.Status != MemberStatusRevoked) ||
			slices.ContainsFunc(rows, func(r driveMemberRow) bool { return r.key == key }) {
			continue
		}
		// The entry the row is named after: one with its e-mail, ready if any.
		named := x
		for j := i + 1; j < len(s.Members) && named.Status != MemberStatusReady; j++ {
			if o := &s.Members[j]; o.Status == MemberStatusReady && keys[j] == key {
				named = o
			}
		}
		ready := named.Status == MemberStatusReady
		// The entries with the e-mail that link the person of the row. While a
		// ready entry has the e-mail, only ready entries link: a revoked one may
		// have been accepted from the instance of someone else.
		links = links[:0]
		for j := range s.Members {
			st := s.Members[j].Status
			if keys[j] == key && (st == MemberStatusReady || (!ready && st == MemberStatusRevoked)) {
				links = append(links, j)
			}
		}
		var from *Member
		fromScore := -1
		for j := range s.Members {
			o := &s.Members[j]
			if o.Status != MemberStatusReady || !slices.ContainsFunc(links, func(l int) bool {
				return persons[j] == persons[l] || (o.Email != "" && strings.EqualFold(o.Email, s.Members[l].Email))
			}) {
				continue
			}
			score := 0
			if !o.ReadOnly {
				score += 2
			}
			if keys[j] == key {
				score++
			}
			if score > fromScore {
				from, fromScore = o, score
			}
		}
		if from == nil {
			continue
		}
		told := *named
		told.Instance, told.ReadOnly, told.Status = from.Instance, from.ReadOnly, MemberStatusReady
		rows = append(rows, driveMemberRow{key: key, told: told, ready: ready})
	}
	return rows
}

// driveMemberDiff is what is told between two tables: a row that goes is
// removed, a row whose instance or right changes is updated. A row that comes,
// or gets the writing, is told only when a ready entry has its e-mail: the
// e-mail of a revoked entry, maybe never accepted, gets nothing new.
func driveMemberDiff(before, after []driveMemberRow) []driveMemberChange {
	var changes []driveMemberChange
	for _, b := range before {
		if !slices.ContainsFunc(after, func(a driveMemberRow) bool { return a.key == b.key }) {
			told := b.told
			told.Status = MemberStatusRevoked
			changes = append(changes, driveMemberChange{MemberRemoved, told})
		}
	}
	for _, a := range after {
		i := slices.IndexFunc(before, func(b driveMemberRow) bool { return b.key == a.key })
		switch {
		case i < 0:
			if a.ready {
				changes = append(changes, driveMemberChange{MemberAdded, a.told})
			}
		case before[i].told.ReadOnly != a.told.ReadOnly || DriveMemberKey(&Member{Instance: before[i].told.Instance}) != DriveMemberKey(&Member{Instance: a.told.Instance}):
			if a.ready || a.told.ReadOnly {
				changes = append(changes, driveMemberChange{MemberUpdated, a.told})
			}
		}
	}
	return changes
}

// DriveMemberRow is the row the side services should keep for the e-mail of
// m, if any: the trace of a loss is sent only while it still holds.
func (s *Sharing) DriveMemberRow(m *Member) (Member, bool) {
	key := driveRowKey(m)
	for _, r := range s.driveMemberRows() {
		if r.key == key {
			return r.told, true
		}
	}
	return Member{}, false
}

// sameDrivePerson tells if two entries are one person for the side services:
// they share her instance or her e-mail.
func sameDrivePerson(a, b *Member) bool {
	return DriveMemberKey(a) == DriveMemberKey(b) || (a.Email != "" && strings.EqualFold(a.Email, b.Email))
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
