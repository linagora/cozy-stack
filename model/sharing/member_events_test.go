package sharing

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/stretchr/testify/require"
)

func withMemberEvents(t *testing.T) {
	t.Helper()
	conf := config.GetConfig()
	events, senders := conf.PointerMemberEvents, conf.PointerSenders
	conf.PointerMemberEvents = true
	conf.PointerSenders = []config.PointerSender{{User: "docs-side-service", App: "docs", Mimes: []string{"application/vnd.twake.docs"}}}
	// The rows built in memory are the saved ones.
	saved := savedSharing
	savedSharing = func(_ *instance.Instance, s *Sharing) (*Sharing, error) { return s, nil }
	t.Cleanup(func() { conf.PointerMemberEvents, conf.PointerSenders, savedSharing = events, senders, saved })
}

// bobAlone is a drive of alice with bob as its only member, ready.
func bobAlone(owner, drive bool) *Sharing {
	return &Sharing{Owner: owner, Drive: drive, Members: []Member{
		{Status: MemberStatusOwner, Instance: "https://alice.example.net"},
		{Instance: "https://bob.example.net", Email: "bob@example.com", Status: MemberStatusReady},
	}}
}

func TestDriveMemberChangedOnTheOwnerOfADrive(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	var changes []MemberChange
	OnDriveMemberChange = func(_ *instance.Instance, _ *Sharing, change MemberChange, _ Member, _ string, _, _ time.Time) {
		changes = append(changes, change)
	}
	t.Cleanup(func() { OnDriveMemberChange = nil })

	for _, s := range []*Sharing{bobAlone(true, true), bobAlone(false, true), bobAlone(true, false)} {
		s.driveMemberChanged(nil, MemberAdded, &s.Members[1])
	}
	require.Equal(t, []MemberChange{MemberAdded}, changes, "only the owner of a drive tells")

	// Without a side service among the senders, nobody reads them.
	config.GetConfig().PointerSenders = nil
	s := bobAlone(true, true)
	revokeEntry(s, 1)
	require.Len(t, changes, 1)

	// Off by default.
	withMemberEvents(t)
	config.GetConfig().PointerMemberEvents = false
	s = bobAlone(true, true)
	s.driveMemberChanged(nil, MemberAdded, &s.Members[1])
	require.Len(t, changes, 1)
}

func TestDriveMemberChangedOnlyForAMemberWhoAccepted(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	var changes []MemberChange
	OnDriveMemberChange = func(_ *instance.Instance, _ *Sharing, change MemberChange, _ Member, _ string, _, _ time.Time) {
		changes = append(changes, change)
	}
	t.Cleanup(func() { OnDriveMemberChange = nil })
	s := &Sharing{Owner: true, Drive: true, Members: []Member{
		{Status: MemberStatusOwner, Instance: "https://alice.example.net"},
		{Email: "carol@example.com", Status: MemberStatusPendingInvitation},
		{Instance: "https://bob.example.net", Email: "bob@example.com", Status: MemberStatusReady},
	}}

	s.driveMemberChanged(nil, MemberUpdated, &s.Members[1])
	revokeEntry(s, 1)
	require.Empty(t, changes)
	revokeEntry(s, 2)
	require.Equal(t, []MemberChange{MemberRemoved}, changes)
}

// R2: the change is dated when the sharing calls the hook, before the read
// of the pointers of the drive: a slow read does not date an older change
// after a newer one.
func TestAMemberChangeIsDatedBeforeTheReadOfThePointers(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	var at, readEnd time.Time
	OnDriveMemberChange = func(_ *instance.Instance, _ *Sharing, _ MemberChange, _ Member, _ string, _, when time.Time) {
		at = when
	}
	DriveHoldsPointers = func(*instance.Instance, *Sharing) (bool, error) {
		time.Sleep(100 * time.Millisecond)
		readEnd = time.Now()
		return true, nil
	}
	t.Cleanup(func() { OnDriveMemberChange, DriveHoldsPointers = nil, nil })
	s := bobAlone(true, true)

	s.driveMemberChanged(nil, MemberAdded, &s.Members[1])
	require.True(t, at.Before(readEnd.Add(-50*time.Millisecond)), "dated %s, read ended %s", at, readEnd)
}

// A writing given back changes only a row a loss may have told: it is told
// on a drive without pointers too, without reading them.
func TestAWritingGivenBackIsToldWithoutThePointers(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	var told []Member
	OnDriveMemberChange = func(_ *instance.Instance, _ *Sharing, change MemberChange, m Member, _ string, _, _ time.Time) {
		require.Equal(t, MemberUpdated, change)
		told = append(told, m)
	}
	read := 0
	DriveHoldsPointers = func(*instance.Instance, *Sharing) (bool, error) { read++; return false, nil }
	t.Cleanup(func() { OnDriveMemberChange, DriveHoldsPointers = nil, nil })

	s := bobAlone(true, true)
	lowerEntry(s, 1)
	s.Members[1].ReadOnly = false
	s.driveMemberChanged(nil, MemberUpdated, &s.Members[1])
	require.Len(t, told, 2)
	require.True(t, told[0].ReadOnly)
	require.False(t, told[1].ReadOnly, "the writing given back is told")
	require.Zero(t, read, "the pointers are not read")
}

// A drive without pointers tells no addition, and every loss: the pointers
// may have left it after the side service gave the documents.
func TestALossIsToldWithoutThePointers(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	var changes []MemberChange
	OnDriveMemberChange = func(_ *instance.Instance, _ *Sharing, change MemberChange, _ Member, _ string, _, _ time.Time) {
		changes = append(changes, change)
	}
	read := 0
	DriveHoldsPointers = func(*instance.Instance, *Sharing) (bool, error) { read++; return false, nil }
	t.Cleanup(func() { OnDriveMemberChange, DriveHoldsPointers = nil, nil })

	s := bobAlone(true, true)
	s.driveMemberChanged(nil, MemberAdded, &s.Members[1])
	lowerEntry(s, 1)
	revokeEntry(s, 1)
	require.Equal(t, []MemberChange{MemberUpdated, MemberRemoved}, changes)
	require.Equal(t, 1, read, "a loss reads no pointer")
}

type toldChange struct {
	change   MemberChange
	email    string
	readOnly bool
	status   string
	// instance is the host of the instance told.
	instance string
}

func recordTold(t *testing.T) *[]toldChange {
	t.Helper()
	var told []toldChange
	OnDriveMemberChange = func(_ *instance.Instance, _ *Sharing, change MemberChange, m Member, _ string, _, _ time.Time) {
		told = append(told, toldChange{change, m.Email, m.ReadOnly, m.Status, DriveMemberKey(&Member{Instance: m.Instance})})
	}
	t.Cleanup(func() { OnDriveMemberChange = nil })
	return &told
}

// bobTwice is a drive where bob has two entries under two e-mails, the
// first one writing, and an invitation of his instance not accepted yet.
func bobTwice() *Sharing {
	return &Sharing{Owner: true, Drive: true, Members: []Member{
		{Status: MemberStatusOwner, Instance: "https://alice.example.net"},
		{Status: MemberStatusReady, Instance: "https://bob.example.net", Email: "bob@example.com"},
		{Status: MemberStatusReady, Instance: "https://BOB.example.net/", Email: "bob@work.example.com", ReadOnly: true},
		{Status: MemberStatusPendingInvitation, Instance: "https://bob.example.net", Email: "bob@home.example.com"},
	}}
}

// revokeEntry traces the loss, revokes the entry, then tells it, as
// revokeMember does.
func revokeEntry(s *Sharing, index int) {
	loss, err := s.traceDriveMemberLoss(nil, index, true)
	if err != nil {
		panic(err)
	}
	s.Members[index].Status = MemberStatusRevoked
	s.tellDriveMemberLoss(nil, loss)
}

// lowerEntry makes the entry read-only, as AddReadOnlyFlag does.
func lowerEntry(s *Sharing, index int) {
	loss, err := s.traceDriveMemberLoss(nil, index, false)
	if err != nil {
		panic(err)
	}
	s.Members[index].ReadOnly = true
	s.tellDriveMemberLoss(nil, loss)
}

// acceptEntry makes the entry ready, as an answer to the invitation does.
func acceptEntry(s *Sharing, index int) {
	s.Members[index].Status = MemberStatusReady
	s.driveMemberChanged(nil, MemberAdded, &s.Members[index])
}

// A trace that cannot be written fails the operation, before anything is
// changed, and nothing is told.
func TestALossIsNeverDoneUntraced(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	told := recordTold(t)
	down := errors.New("couchdb is down")
	var traced []MemberChange
	WriteDriveMemberTrace = func(_ *instance.Instance, _ *Sharing, change MemberChange, _ Member, _ string, _ time.Time) error {
		traced = append(traced, change)
		return down
	}
	t.Cleanup(func() { WriteDriveMemberTrace = nil })
	s := bobTwice()
	_, err := s.traceDriveMemberLoss(nil, 1, false)
	require.ErrorIs(t, err, down)
	_, err = s.traceDriveMemberLoss(nil, 1, true)
	require.ErrorIs(t, err, down)
	require.Equal(t, []MemberChange{MemberUpdated, MemberRemoved}, traced, "a right lowered and an entry revoked are traced")
	require.Empty(t, *told)
	require.Equal(t, MemberStatusReady, s.Members[1].Status)
}

// A person in the drive under two entries loses the e-mail of the entry
// revoked at once, and keeps the right left under the other one. The
// invitation not accepted is never told.
func TestARevokedEntryIsRemovedUnderItsEmailAtOnce(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)

	// The writing entry goes first: the read-only one is left.
	told := recordTold(t)
	s := bobTwice()
	revokeEntry(s, 1)
	revokeEntry(s, 2)
	require.Equal(t, []toldChange{
		{MemberRemoved, "bob@example.com", false, MemberStatusRevoked, bobHost},
		{MemberUpdated, "bob@work.example.com", true, MemberStatusReady, bobHost},
		{MemberRemoved, "bob@work.example.com", true, MemberStatusRevoked, bobHost},
	}, *told)

	// The other order: the writing entry is left.
	told = recordTold(t)
	s = bobTwice()
	revokeEntry(s, 2)
	revokeEntry(s, 1)
	require.Equal(t, []toldChange{
		{MemberRemoved, "bob@work.example.com", false, MemberStatusRevoked, bobHost},
		{MemberRemoved, "bob@example.com", false, MemberStatusRevoked, bobHost},
	}, *told)

	require.Equal(t, "bob.example.net", DriveMemberKey(&Member{Instance: "https://Bob.example.net"}))
	require.Equal(t, "carol@example.com", DriveMemberKey(&Member{Email: "Carol@example.com"}))
}

// An entry made ready without an instance (by an e-mail delegated to an open
// sharing) is out of the full list of the drive, so out of the table too: it
// makes no row, and the row of its e-mail is read from the entry with an
// instance.
func TestAReadyEntryWithoutInstanceMakesNoRow(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	noInstance := func() *Sharing {
		return &Sharing{Owner: true, Drive: true, Members: []Member{
			{Status: MemberStatusOwner, Instance: "https://alice.example.net"},
			{Status: MemberStatusReady, Instance: "https://bob.example.net", Email: "bob@example.com", ReadOnly: true},
			{Status: MemberStatusReady, Email: "bob@example.com"},
		}}
	}

	told := recordTold(t)
	s := noInstance()
	revokeEntry(s, 1)
	require.Equal(t, []toldChange{{MemberRemoved, "bob@example.com", true, MemberStatusRevoked, bobHost}}, *told)

	told = recordTold(t)
	s = noInstance()
	revokeEntry(s, 2)
	require.Empty(t, *told, "never in the list, never removed")
	alone := &Sharing{Members: []Member{noInstance().Members[0], noInstance().Members[2]}}
	_, ok := alone.DriveMemberRow(&Member{Email: "bob@example.com"})
	require.False(t, ok, "no row for an entry without instance")
}

// The side services keep one row per e-mail: a lowered right is told under
// each e-mail of the person, an addition under its own.
func TestARightIsToldUnderEachEmailOfThePerson(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	told := recordTold(t)
	s := bobTwice()
	acceptEntry(s, 3)
	require.Equal(t, []toldChange{{MemberAdded, "bob@home.example.com", false, MemberStatusReady, bobHost}}, *told,
		"the entry that accepts gets the writing of the person")

	told = recordTold(t)
	s = bobTwice()
	lowerEntry(s, 1)
	require.Equal(t, []toldChange{
		{MemberUpdated, "bob@example.com", true, MemberStatusReady, bobHost},
		{MemberUpdated, "bob@work.example.com", true, MemberStatusReady, bobHost},
	}, *told)
}

// Two entries under the same e-mail and instance are one row.
func TestTwoEntriesUnderOneEmailAreToldAsOnePerson(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	twice := func() *Sharing {
		return &Sharing{Owner: true, Drive: true, Members: []Member{
			{Status: MemberStatusOwner, Instance: "https://alice.example.net"},
			{Status: MemberStatusReady, Instance: "https://bob.example.net", Email: "bob@example.com"},
			{Status: MemberStatusReady, Instance: "https://bob.example.net", Email: "bob@example.com", ReadOnly: true},
		}}
	}

	told := recordTold(t)
	s := twice()
	revokeEntry(s, 2)
	require.Empty(t, *told, "the read-only entry goes, the writing stays")

	told = recordTold(t)
	s = twice()
	revokeEntry(s, 1)
	revokeEntry(s, 2)
	require.Equal(t, []toldChange{
		{MemberUpdated, "bob@example.com", true, MemberStatusReady, bobHost},
		{MemberRemoved, "bob@example.com", true, MemberStatusRevoked, bobHost},
	}, *told)

	told = recordTold(t)
	s = twice()
	s.Members[2].ReadOnly = false
	lowerEntry(s, 1)
	require.Empty(t, *told, "the other entry still writes")
}

// Each revocation removes the e-mail of its entry, whatever the order, and a
// reinvitation accepted in between is added under its own.
func TestEachRevocationRemovesItsEmail(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	thrice := func() *Sharing {
		return &Sharing{Owner: true, Drive: true, Members: []Member{
			{Status: MemberStatusOwner, Instance: "https://alice.example.net"},
			{Status: MemberStatusReady, Instance: "https://bob.example.net", Email: "bob@a.example.com"},
			{Status: MemberStatusReady, Instance: "https://bob.example.net", Email: "bob@b.example.com", ReadOnly: true},
			{Status: MemberStatusReady, Instance: "https://bob.example.net", Email: "bob@c.example.com", ReadOnly: true},
		}}
	}
	removals := func(told []toldChange) []string {
		var emails []string
		for _, c := range told {
			if c.change == MemberRemoved {
				emails = append(emails, c.email)
			}
		}
		return emails
	}
	all := []string{"bob@a.example.com", "bob@b.example.com", "bob@c.example.com"}
	for _, order := range [][]int{{1, 2, 3}, {1, 3, 2}, {2, 1, 3}, {2, 3, 1}, {3, 1, 2}, {3, 2, 1}} {
		told := recordTold(t)
		s := thrice()
		for n, i := range order {
			revokeEntry(s, i)
			require.Equal(t, n+1, len(removals(*told)), "order %v", order)
			require.Equal(t, all[i-1], removals(*told)[n], "order %v", order)
		}
	}

	told := recordTold(t)
	s := thrice()
	revokeEntry(s, 1)
	revokeEntry(s, 2)
	s.Members = append(s.Members, Member{Status: MemberStatusPendingInvitation, Instance: "https://bob.example.net", Email: "bob@d.example.com"})
	acceptEntry(s, 4)
	require.Contains(t, *told, toldChange{MemberAdded, "bob@d.example.com", false, MemberStatusReady, bobHost})
	revokeEntry(s, 3)
	revokeEntry(s, 4)
	require.Equal(t, append(all, "bob@d.example.com"), removals(*told))
}

// Two entries under one e-mail on two instances are one row, read from one
// ready entry: the writing one, else the first with the e-mail.
func TestOneEmailOnTwoInstancesIsOnePerson(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	const other = "bob.other.example"
	twice := func(otherStatus string, otherReadOnly bool) *Sharing {
		return &Sharing{Owner: true, Drive: true, Members: []Member{
			{Status: MemberStatusOwner, Instance: "https://alice.example.net"},
			{Status: MemberStatusReady, Instance: "https://bob.example.net", Email: "bob@example.com"},
			{Status: otherStatus, Instance: "https://bob.other.example", Email: "Bob@example.com", ReadOnly: otherReadOnly},
		}}
	}

	told := recordTold(t)
	s := twice(MemberStatusReady, true)
	revokeEntry(s, 2)
	revokeEntry(s, 1)
	require.Equal(t, []toldChange{{MemberRemoved, "bob@example.com", false, MemberStatusRevoked, bobHost}}, *told,
		"the revoked instance is never told; one removal for the e-mail")

	told = recordTold(t)
	s = twice(MemberStatusPendingInvitation, true)
	acceptEntry(s, 2)
	s.Members[2].ReadOnly = false
	lowerEntry(s, 2)
	require.Empty(t, *told, "the row stays read from the entry that writes")

	told = recordTold(t)
	s = twice(MemberStatusReady, true)
	revokeEntry(s, 1)
	require.Equal(t, []toldChange{{MemberUpdated, "Bob@example.com", true, MemberStatusReady, other}}, *told,
		"the writing entry goes: the row is read from the one left, its instance with its right")

	told = recordTold(t)
	s = twice(MemberStatusPendingInvitation, true)
	s.Members[1].ReadOnly = true
	acceptEntry(s, 2)
	require.Empty(t, *told, "on equal rights, the first entry with the e-mail")
}

// The person of a row is the entries with its e-mail, and the entries with
// the instance of one of them: a row may be read from an entry another row
// does not count.
func TestARowIsReadFromTheEntriesOfItsEmail(t *testing.T) {
	s := &Sharing{Members: []Member{
		{Status: MemberStatusOwner, Instance: "https://alice.example.net"},
		{Status: MemberStatusReady, Instance: "https://a.example.net", Email: "one@example.com", ReadOnly: true},
		{Status: MemberStatusReady, Instance: "https://a.example.net", Email: "two@example.com", ReadOnly: true},
		{Status: MemberStatusReady, Instance: "https://b.example.net", Email: "two@example.com"},
	}}
	one, ok := s.DriveMemberRow(&Member{Email: "one@example.com"})
	require.True(t, ok)
	require.Equal(t, []any{"a.example.net", true}, []any{DriveMemberKey(&Member{Instance: one.Instance}), one.ReadOnly})
	two, ok := s.DriveMemberRow(&Member{Email: "two@example.com"})
	require.True(t, ok)
	require.Equal(t, []any{"b.example.net", false}, []any{DriveMemberKey(&Member{Instance: two.Instance}), two.ReadOnly})
}

// An invitation revoked before it was accepted, for an instance with a ready
// entry, is given nothing: neither an addition nor the writing.
func TestARevokedInvitationIsGivenNothing(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	told := recordTold(t)
	s := &Sharing{Owner: true, Drive: true, Members: []Member{
		{Status: MemberStatusOwner, Instance: "https://alice.example.net"},
		{Status: MemberStatusReady, Instance: "https://bob.example.net", Email: "bob@example.com", ReadOnly: true},
		{Status: MemberStatusPendingInvitation, Instance: "https://bob.example.net", Email: "carol@example.com"},
	}}
	revokeEntry(s, 2)
	s.Members[1].ReadOnly = false
	s.driveMemberChanged(nil, MemberUpdated, &s.Members[1])
	require.Equal(t, []toldChange{{MemberUpdated, "bob@example.com", false, MemberStatusReady, bobHost}}, *told)
}

// An invitation of bob accepted from the instance of mallory, then revoked,
// does not make mallory bob: once bob accepts from his own instance, his row
// is read from his entry only.
func TestARevokedEntryDoesNotLinkARowWithAReadyEntry(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	told := recordTold(t)
	s := &Sharing{Owner: true, Drive: true, Members: []Member{
		{Status: MemberStatusOwner, Instance: "https://alice.example.net"},
		{Status: MemberStatusRevoked, Instance: "https://mallory.example.org", Email: "bob@example.com"},
		{Status: MemberStatusReady, Instance: "https://mallory.example.org", Email: "mallory@example.org"},
		{Status: MemberStatusPendingInvitation, Instance: "https://bob.example.net", Email: "bob@example.com", ReadOnly: true},
	}}
	acceptEntry(s, 3)
	require.Equal(t, []toldChange{{MemberAdded, "bob@example.com", true, MemberStatusReady, bobHost}}, *told)
	row, ok := s.DriveMemberRow(&Member{Email: "bob@example.com"})
	require.True(t, ok)
	require.Equal(t, []any{bobHost, true}, []any{DriveMemberKey(&Member{Instance: row.Instance}), row.ReadOnly})
}

// Every drive of three entries, under one to three e-mails and instances,
// ready, revoked or pending, reading or writing, and every change of one
// entry: a row with a ready entry under its e-mail is read from a ready
// entry of the person of one of them; an e-mail without a ready entry is
// never added nor given the writing; the side services, applying the events
// to the table before, keep the table after.
func TestEveryDriveOfThreeEntriesKeepsTheRulesOfTheTable(t *testing.T) {
	type view struct {
		instance string
		readOnly bool
	}
	viewOf := func(rows []driveMemberRow) map[string]view {
		v := map[string]view{}
		for _, r := range rows {
			v[r.key] = view{DriveMemberKey(&Member{Instance: r.told.Instance}), r.told.ReadOnly}
		}
		return v
	}
	hasReady := func(s *Sharing, key string) bool {
		return slices.ContainsFunc(s.Members, func(x Member) bool { return x.Status == MemberStatusReady && driveRowKey(&x) == key })
	}
	checkRows := func(s *Sharing) {
		for _, r := range s.driveMemberRows() {
			if !hasReady(s, r.key) {
				continue
			}
			ok := slices.ContainsFunc(s.Members, func(o Member) bool {
				return o.Status == MemberStatusReady && o.Instance == r.told.Instance && o.ReadOnly == r.told.ReadOnly &&
					slices.ContainsFunc(s.Members, func(x Member) bool {
						return x.Status == MemberStatusReady && driveRowKey(&x) == r.key && sameDrivePerson(&o, &x)
					})
			})
			require.True(t, ok, "row %s read from no ready entry of its person: %+v", r.key, s.Members)
		}
	}
	checkChange := func(before, after *Sharing) {
		b, a := before.driveMemberRows(), after.driveMemberRows()
		applied := viewOf(b)
		for _, c := range driveMemberDiff(b, a) {
			key := driveRowKey(&c.told)
			if !hasReady(before, key) && !hasReady(after, key) {
				require.False(t, c.change == MemberAdded || (c.change == MemberUpdated && !c.told.ReadOnly), "%s given %s %v: %+v -> %+v", key, c.change, c.told.ReadOnly, before.Members, after.Members)
			}
			if c.change == MemberRemoved {
				delete(applied, key)
			} else {
				applied[key] = view{DriveMemberKey(&Member{Instance: c.told.Instance}), c.told.ReadOnly}
			}
		}
		require.Equal(t, viewOf(a), applied, "%+v -> %+v", before.Members, after.Members)
	}

	emails := []string{"a@example.com", "b@example.com", "c@example.com"}
	instances := []string{"https://a.example.net", "https://b.example.net", "https://c.example.net"}
	statuses := []string{MemberStatusReady, MemberStatusRevoked, MemberStatusPendingInvitation}
	var entries []Member
	for _, e := range emails {
		for _, i := range instances {
			for _, st := range statuses {
				for _, ro := range []bool{false, true} {
					entries = append(entries, Member{Email: e, Instance: i, Status: st, ReadOnly: ro})
				}
			}
		}
	}
	for _, x := range entries {
		for _, y := range entries {
			for _, z := range entries {
				s := &Sharing{Members: []Member{{Status: MemberStatusOwner, Instance: "https://alice.example.net"}, x, y, z}}
				checkRows(s)
				for i := 1; i < len(s.Members); i++ {
					m := s.Members[i]
					var changes []func(*Member)
					switch {
					case m.Status == MemberStatusPendingInvitation:
						changes = append(changes, func(m *Member) { m.Status = MemberStatusReady })
					case m.Status == MemberStatusReady:
						changes = append(changes, func(m *Member) { m.Status = MemberStatusRevoked })
						if m.ReadOnly {
							changes = append(changes, func(m *Member) { m.ReadOnly = false })
						} else {
							changes = append(changes, func(m *Member) { m.ReadOnly = true })
						}
					}
					for _, change := range changes {
						after := &Sharing{Members: slices.Clone(s.Members)}
						change(&after.Members[i])
						checkChange(s, after)
					}
				}
			}
		}
	}
}

// The tables and the diff of a revocation, on a drive of n members, two per
// instance.
func BenchmarkDriveMemberRevocation(b *testing.B) {
	for _, n := range []int{90, 300} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			s := &Sharing{Members: []Member{{Status: MemberStatusOwner, Instance: "https://alice.example.net"}}}
			for i := 0; i < n; i++ {
				s.Members = append(s.Members, Member{Status: MemberStatusReady, ReadOnly: i%2 == 0,
					Email: fmt.Sprintf("m%d@example.com", i), Instance: fmt.Sprintf("https://m%d.example.net", i/2)})
			}
			after := &Sharing{Members: slices.Clone(s.Members)}
			after.Members[n/2].Status = MemberStatusRevoked
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				driveMemberDiff(s.driveMemberRows(), after.driveMemberRows())
			}
		})
	}
}

const bobHost = "bob.example.net"
