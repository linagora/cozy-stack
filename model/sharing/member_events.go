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

// OnDriveMemberChange is called by the owner of a shared drive once a change
// of a ready member is saved. The package of the
// pointers sets it: it publishes the change for the side services. A failure
// there never fails the sharing. at is when the change was saved: the side
// service orders the changes of a member by it, and a list of the drive read
// before the save is older. traced names the event: the time of its trace,
// or at when it has none.
var OnDriveMemberChange func(inst *instance.Instance, s *Sharing, change MemberChange, m Member, traced, at time.Time)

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

// DriveHoldsPointers tells if the additions to a drive are published: it
// holds a pointer of a side service that an app of the instance declares, or
// the events of every drive are on. The package of the pointers sets it.
var DriveHoldsPointers func(inst *instance.Instance, s *Sharing) (bool, error)

// driveMemberChanged tells what changes for the side services once the entry
// m has accepted, or got the writing. An invitee has been given nothing yet:
// her e-mail stays off the bus. A writing given back is told as the losses
// are: it changes only a row a loss may have told.
func (s *Sharing) driveMemberChanged(inst *instance.Instance, change MemberChange, m *Member) {
	at := time.Now().UTC()
	if m.Status != MemberStatusReady {
		return
	}
	if change == MemberAdded && !s.publishesMemberChanges(inst) || change != MemberAdded && !s.publishesMemberLosses() {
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
	changes := driveMemberDiff(before.driveMemberRows(), s.driveMemberRows())
	if len(changes) == 0 {
		return
	}
	// Read again once dated: a revocation saved meanwhile is seen here, and
	// one saved later is dated later, so an older grant never wins over it.
	saved, err := savedSharing(inst, s)
	if err != nil {
		inst.Logger().WithNamespace("sharing").
			Errorf("Cannot read drive %s again to tell a change of its members: %s", s.SID, err)
		return
	}
	for _, c := range changes {
		if stillSaved(saved, c) {
			OnDriveMemberChange(inst, s, c.change, c.told, at, at)
		}
	}
}

// savedSharing reads the sharing as it is saved. The tests of the rows in
// memory replace it.
var savedSharing = func(inst *instance.Instance, s *Sharing) (*Sharing, error) {
	return FindSharing(inst, s.SID)
}

// stillSaved tells if the saved sharing still holds the row a change tells,
// with the same right and instance, or no row for a removal.
func stillSaved(saved *Sharing, c driveMemberChange) bool {
	row, ok := saved.DriveMemberRow(&c.told)
	if c.change == MemberRemoved {
		return !ok
	}
	return ok && row.ReadOnly == c.told.ReadOnly &&
		DriveMemberKey(&Member{Instance: row.Instance}) == DriveMemberKey(&Member{Instance: c.told.Instance})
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
// read-only, what the side services lose, and traces it. A loss is told for
// every drive, whatever its pointers and apps: the pointers that made the
// side service give the documents may have left the drive since.
func (s *Sharing) traceDriveMemberLoss(inst *instance.Instance, index int, revoked bool) (*driveMemberLoss, error) {
	if s.Members[index].Status != MemberStatusReady || !s.publishesMemberLosses() {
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

// tellDriveMemberLoss tells a loss once the sharing is saved, dated then.
func (s *Sharing) tellDriveMemberLoss(inst *instance.Instance, loss *driveMemberLoss) {
	if loss == nil {
		return
	}
	at := time.Now().UTC()
	for _, c := range loss.changes {
		OnDriveMemberChange(inst, s, c.change, c.told, loss.at, at)
	}
}

// OutOfDriveLists tells if the entry sees the drive without an instance: the
// lists of its members told to the side services, the full one and the rows
// of the changes, leave it out.
func (m *Member) OutOfDriveLists() bool {
	return (m.Status == MemberStatusReady || m.Status == MemberStatusOwner) && m.Instance == ""
}

// driveMemberRow is what the side services keep for an e-mail of a drive, one
// per e-mail: told has the e-mail, and the instance and the right of the
// ready entry the row is read from.
type driveMemberRow struct {
	key  string
	told Member
}

func driveRowKey(m *Member) string {
	if m.Email == "" {
		return "instance:" + DriveMemberKey(m)
	}
	return strings.ToLower(m.Email)
}

// driveMemberRows is the table of the side services for the drive: a row for
// the e-mail of each ready entry, read from a ready entry of the person of a
// ready entry with that e-mail: a writing one, else one with the e-mail, else
// the first. A ready entry without an instance is out of the full list of the
// drive, so out of the table: it makes no row and gives none its right.
func (s *Sharing) driveMemberRows() []driveMemberRow {
	// Indexed by e-mail and by person, as the revocation of a whole drive
	// builds the table twice per member: a drive may have thousands.
	keys := make([]string, len(s.Members))
	persons := make([]string, len(s.Members))
	listed := make([]bool, len(s.Members))
	byKey := make(map[string][]int)
	byPerson := make(map[string][]int)
	for i := range s.Members {
		m := &s.Members[i]
		keys[i], persons[i] = driveRowKey(m), DriveMemberKey(m)
		listed[i] = m.Status == MemberStatusReady && !m.OutOfDriveLists()
		if listed[i] {
			byKey[keys[i]] = append(byKey[keys[i]], i)
			byPerson[persons[i]] = append(byPerson[persons[i]], i)
		}
	}
	var rows []driveMemberRow
	made := make(map[string]bool)
	for i := range s.Members {
		key := keys[i]
		if !listed[i] || made[key] {
			continue
		}
		made[key] = true
		// The ready entries with the e-mail link the person of the row; the
		// entries with the same e-mail are among them.
		from, fromScore := i, -1
		consider := func(j int) {
			score := 0
			if !s.Members[j].ReadOnly {
				score += 2
			}
			if keys[j] == key {
				score++
			}
			if score > fromScore || (score == fromScore && j < from) {
				from, fromScore = j, score
			}
		}
		for _, l := range byKey[key] {
			for _, j := range byPerson[persons[l]] {
				consider(j)
			}
			consider(l)
		}
		told := s.Members[i]
		told.Instance, told.ReadOnly = s.Members[from].Instance, s.Members[from].ReadOnly
		rows = append(rows, driveMemberRow{key: key, told: told})
	}
	return rows
}

// driveMemberDiff is what is told between two tables: a row that goes is
// removed, a row that comes is added, a row whose instance or right changes
// is updated.
func driveMemberDiff(before, after []driveMemberRow) []driveMemberChange {
	inAfter := make(map[string]bool, len(after))
	for _, a := range after {
		inAfter[a.key] = true
	}
	// The first row of a key, as a scan finds it.
	inBefore := make(map[string]int, len(before))
	for i := len(before) - 1; i >= 0; i-- {
		inBefore[before[i].key] = i
	}
	var changes []driveMemberChange
	for _, b := range before {
		if !inAfter[b.key] {
			told := b.told
			told.Status = MemberStatusRevoked
			changes = append(changes, driveMemberChange{MemberRemoved, told})
		}
	}
	for _, a := range after {
		i, ok := inBefore[a.key]
		switch {
		case !ok:
			changes = append(changes, driveMemberChange{MemberAdded, a.told})
		case before[i].told.ReadOnly != a.told.ReadOnly || DriveMemberKey(&Member{Instance: before[i].told.Instance}) != DriveMemberKey(&Member{Instance: a.told.Instance}):
			changes = append(changes, driveMemberChange{MemberUpdated, a.told})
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

// publishesMemberLosses tells if the losses of the members of the drive are
// published, for a drive the instance owns: pointers.member_events is on with
// a side service among the senders, or pointers.drive_events is on.
func (s *Sharing) publishesMemberLosses() bool {
	conf := config.GetConfig()
	if !s.Owner || !s.Drive || OnDriveMemberChange == nil {
		return false
	}
	return conf.PointerMemberEvents && len(conf.PointerSenders) > 0 || conf.PointerDriveEvents
}

// publishesMemberChanges tells if the additions to the drive are published:
// as its losses, and only when the drive holds a pointer of a side service,
// or pointers.drive_events is on. That is read once for the sharing in
// memory. When it cannot be read, the change is published.
func (s *Sharing) publishesMemberChanges(inst *instance.Instance) bool {
	if !s.publishesMemberLosses() {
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
