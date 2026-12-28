package sharing

import (
	"errors"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/stretchr/testify/require"
)

func withMemberEvents(t *testing.T) {
	t.Helper()
	conf := config.GetConfig()
	events := conf.PointerMemberEvents
	conf.PointerMemberEvents = true
	t.Cleanup(func() { conf.PointerMemberEvents = events })
}

func TestDriveMemberChangedOnTheOwnerOfADrive(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	var changes []MemberChange
	OnDriveMemberChange = func(_ *instance.Instance, _ *Sharing, change MemberChange, _ Member, _ time.Time) {
		changes = append(changes, change)
	}
	t.Cleanup(func() { OnDriveMemberChange = nil })
	m := &Member{Instance: "https://bob.example.net", Email: "bob@example.com", Status: MemberStatusReady}

	(&Sharing{Owner: true, Drive: true}).driveMemberChanged(nil, MemberAdded, m)
	(&Sharing{Owner: false, Drive: true}).driveMemberChanged(nil, MemberUpdated, m)
	(&Sharing{Owner: true, Drive: false}).driveMemberChanged(nil, MemberRemoved, m)
	require.Equal(t, []MemberChange{MemberAdded}, changes, "only the owner of a drive tells")

	// Off by default.
	config.GetConfig().PointerMemberEvents = false
	(&Sharing{Owner: true, Drive: true}).driveMemberChanged(nil, MemberAdded, m)
	require.Len(t, changes, 1)
}

func TestDriveMemberChangedOnlyForAMemberWhoAccepted(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	var changes []MemberChange
	OnDriveMemberChange = func(_ *instance.Instance, _ *Sharing, change MemberChange, _ Member, _ time.Time) {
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
	OnDriveMemberChange = func(_ *instance.Instance, _ *Sharing, _ MemberChange, _ Member, when time.Time) { at = when }
	DriveHoldsPointers = func(*instance.Instance, *Sharing, bool) (bool, error) {
		time.Sleep(100 * time.Millisecond)
		readEnd = time.Now()
		return true, nil
	}
	t.Cleanup(func() { OnDriveMemberChange, DriveHoldsPointers = nil, nil })
	m := &Member{Instance: "https://bob.example.net", Email: "bob@example.com", Status: MemberStatusReady}

	(&Sharing{Owner: true, Drive: true}).driveMemberChanged(nil, MemberUpdated, m)
	require.True(t, at.Before(readEnd.Add(-50*time.Millisecond)), "dated %s, read ended %s", at, readEnd)
}

// The same sharing reads the pointers of the drive once for its additions
// and once for its removals: a removal counts them without their app.
func TestAnAdditionAndARemovalReadThePointersApart(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	var changes []MemberChange
	OnDriveMemberChange = func(_ *instance.Instance, _ *Sharing, change MemberChange, _ Member, _ time.Time) {
		changes = append(changes, change)
	}
	DriveHoldsPointers = func(_ *instance.Instance, _ *Sharing, removal bool) (bool, error) { return removal, nil }
	t.Cleanup(func() { OnDriveMemberChange, DriveHoldsPointers = nil, nil })
	s := &Sharing{Owner: true, Drive: true, Members: []Member{
		{Status: MemberStatusOwner, Instance: "https://alice.example.net"},
		{Instance: "https://bob.example.net", Email: "bob@example.com", Status: MemberStatusReady},
	}}

	s.driveMemberChanged(nil, MemberAdded, &s.Members[1])
	revokeEntry(s, 1)
	s.Members[1].Status = MemberStatusReady
	s.driveMemberChanged(nil, MemberUpdated, &s.Members[1])
	require.Equal(t, []MemberChange{MemberRemoved}, changes)
}

type toldChange struct {
	change   MemberChange
	email    string
	readOnly bool
	status   string
}

func recordTold(t *testing.T) *[]toldChange {
	t.Helper()
	var told []toldChange
	OnDriveMemberChange = func(_ *instance.Instance, _ *Sharing, change MemberChange, m Member, _ time.Time) {
		told = append(told, toldChange{change, m.Email, m.ReadOnly, m.Status})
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

// A trace that cannot be written fails the operation, before anything is
// changed, and nothing is told.
func TestALossIsNeverDoneUntraced(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	told := recordTold(t)
	down := errors.New("couchdb is down")
	var traced []MemberChange
	TraceDriveMemberLoss = func(_ *instance.Instance, _ *Sharing, change MemberChange, _ Member, _ time.Time) error {
		traced = append(traced, change)
		return down
	}
	t.Cleanup(func() { TraceDriveMemberLoss = nil })
	s := bobTwice()
	_, err := s.traceDriveMemberLoss(nil, 2, false)
	require.ErrorIs(t, err, down)
	_, err = s.traceDriveMemberLoss(nil, 1, true)
	require.ErrorIs(t, err, down)
	require.Equal(t, []MemberChange{MemberUpdated, MemberUpdated}, traced, "a right lowered and an entry revoked are traced")
	require.Empty(t, *told)
	require.Equal(t, MemberStatusReady, s.Members[1].Status)
}

// A person in the drive under two entries keeps her access when one is
// revoked: no removal is told, but the right her other entries give. Her
// entries are found by her instance, or by her e-mail while she has none.
func TestARemovalIsNotToldWhileAnotherEntryHasTheSameInstance(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)

	// The writing entry goes first: the read-only one is left.
	told := recordTold(t)
	s := bobTwice()
	revokeEntry(s, 1)
	revokeEntry(s, 2)
	require.Equal(t, []toldChange{
		{MemberUpdated, "bob@example.com", true, MemberStatusReady},
		{MemberRemoved, "bob@work.example.com", true, MemberStatusRevoked},
	}, *told, "the invitation not accepted gives no right")

	// The other order: the writing entry is left, so is the writing.
	told = recordTold(t)
	s = bobTwice()
	revokeEntry(s, 2)
	revokeEntry(s, 1)
	require.Equal(t, []toldChange{
		{MemberUpdated, "bob@work.example.com", false, MemberStatusReady},
		{MemberRemoved, "bob@example.com", false, MemberStatusRevoked},
	}, *told)

	require.Equal(t, "bob.example.net", DriveMemberKey(&Member{Instance: "https://Bob.example.net"}))
	require.Equal(t, "carol@example.com", DriveMemberKey(&Member{Email: "Carol@example.com"}))
}

// The side services apply each event to the e-mail of the entry: two entries
// under the same e-mail and instance are told as one person, or the change of
// one would take the right of the other away.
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
	require.Equal(t, []toldChange{{MemberUpdated, "bob@example.com", false, MemberStatusReady}}, *told,
		"the read-only entry goes, the writing stays")

	told = recordTold(t)
	s = twice()
	revokeEntry(s, 1)
	revokeEntry(s, 2)
	require.Equal(t, []toldChange{
		{MemberUpdated, "bob@example.com", true, MemberStatusReady},
		{MemberRemoved, "bob@example.com", true, MemberStatusRevoked},
	}, *told)

	told = recordTold(t)
	s = twice()
	s.Members[2].ReadOnly = false
	loss, err := s.traceDriveMemberLoss(nil, 1, false)
	require.NoError(t, err)
	s.Members[1].ReadOnly = true
	s.tellDriveMemberLoss(nil, loss)
	require.Equal(t, []toldChange{{MemberUpdated, "bob@example.com", false, MemberStatusReady}}, *told,
		"the other entry still writes")
}

// An entry that accepts, or whose read-only flag changes, is told with the
// widest right of the ready entries of her person.
func TestAMemberIsToldTheWidestRightOfHerEntries(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	told := recordTold(t)
	s := bobTwice()
	s.driveMemberChanged(nil, MemberAdded, &s.Members[2])
	s.Members[1].ReadOnly = true
	s.driveMemberChanged(nil, MemberUpdated, &s.Members[1])
	require.Equal(t, []toldChange{
		{MemberAdded, "bob@work.example.com", false, MemberStatusReady},
		{MemberUpdated, "bob@example.com", true, MemberStatusReady},
	}, *told)
}
