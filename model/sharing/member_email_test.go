package sharing

import (
	"slices"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

// emailChange is a change told to the side services, with the e-mail of its
// row and the former one.
type emailChange struct {
	change, email, previous string
}

// bob is the instance of Bob, a member of the drives of the tests.
var bob = &instance.Instance{Domain: "bob.cozy.tools"}

func catchDriveMemberChanges(t *testing.T, inst *instance.Instance, sid string) (*[]emailChange, *[]emailChange) {
	t.Helper()
	var told, traced []emailChange
	OnDriveMemberChange = func(_ *instance.Instance, _ *Sharing, change MemberChange, m Member, previous string, _, _ time.Time) {
		told = append(told, emailChange{string(change), m.Email, previous})
	}
	WriteDriveMemberTrace = func(_ *instance.Instance, _ *Sharing, change MemberChange, m Member, previous string, _ time.Time) error {
		stored, err := FindSharing(inst, sid)
		require.NoError(t, err)
		require.False(t, slices.ContainsFunc(stored.Members, func(o Member) bool { return o.Email == m.Email && previous != "" }), "traced before the save")
		traced = append(traced, emailChange{string(change), m.Email, previous})
		return nil
	}
	t.Cleanup(func() { OnDriveMemberChange, WriteDriveMemberTrace = nil, nil })
	return &told, &traced
}

// Bob changes his e-mail: his entries in the drive take it, and the side
// services move his row to it in one update, traced before the save.
func TestAMemberWhoChangesHerEmailIsToldAsOneUpdate(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	s := createDriveSharingForGroupTest(t, inst, "New e-mail")
	s.Members = append(s.Members,
		Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@old.example"},
		Member{Status: MemberStatusReady, Instance: "https://dave.cozy.tools", Email: "dave@example.net", ReadOnly: true},
		// Invited under another address, not in yet: left alone.
		Member{Status: MemberStatusMailNotSent, Instance: "https://bob.cozy.tools", Email: "bob@pending.example"},
	)
	s.Credentials = []Credentials{{}, {}, {}}
	require.NoError(t, couchdb.UpdateDoc(inst, s))
	told, traced := catchDriveMemberChanges(t, inst, s.SID)

	require.NoError(t, ChangeDriveMemberEmail(inst, s.SID, bob, "bob@new.example"))
	stored, err := FindSharing(inst, s.SID)
	require.NoError(t, err)
	require.Equal(t, "bob@new.example", stored.Members[1].Email)
	require.Equal(t, "dave@example.net", stored.Members[2].Email)
	require.Equal(t, "bob@pending.example", stored.Members[3].Email)
	want := []emailChange{{"updated", "bob@new.example", "bob@old.example"}}
	require.Equal(t, want, *traced)
	require.Equal(t, want, *told)
	require.True(t, job.System().HasTrigger(inst, job.TriggerInfos{Type: "@in", WorkerType: MembersWorker}), "the copies of the members learn it")

	// Again: nothing changes, nothing is told.
	require.NoError(t, ChangeDriveMemberEmail(inst, s.SID, bob, "BOB@new.example"))
	require.Len(t, *told, 1)
	require.Len(t, *traced, 1)
}

// Bob had two ready entries under two e-mails: one row stays, under the new
// e-mail, and the row of the other e-mail goes.
func TestTwoEntriesOfAMemberWhoChangesHerEmailEndOnOneRow(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	s := createDriveSharingForGroupTest(t, inst, "Two entries")
	s.Members = append(s.Members,
		Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@old.example", ReadOnly: true},
		Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@alias.example"},
	)
	s.Credentials = []Credentials{{}, {}}
	require.NoError(t, couchdb.UpdateDoc(inst, s))
	told, _ := catchDriveMemberChanges(t, inst, s.SID)

	require.NoError(t, ChangeDriveMemberEmail(inst, s.SID, bob, "bob@new.example"))
	stored, err := FindSharing(inst, s.SID)
	require.NoError(t, err)
	require.Equal(t, "bob@new.example", stored.Members[1].Email)
	require.Equal(t, "bob@new.example", stored.Members[2].Email)
	require.ElementsMatch(t, []emailChange{
		{"removed", "bob@alias.example", ""},
		{"updated", "bob@new.example", "bob@old.example"},
	}, *told)
}

// Bob, in the drive under two entries with their codes, changes his e-mail:
// each code still finds its entry, and the former address, invited again,
// gets a code of its own.
func TestTheCodesOfAMemberWhoChangesHerEmailFollowHer(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	s := createDriveSharingForGroupTest(t, inst, "Codes")
	s.Members = append(s.Members,
		Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@old.example"},
		Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@alias.example"},
	)
	s.Credentials = []Credentials{{}, {}}
	require.NoError(t, couchdb.UpdateDoc(inst, s))
	first, err := s.GetInteractCode(inst, &s.Members[1], 1)
	require.NoError(t, err)
	second, err := s.GetInteractCode(inst, &s.Members[2], 2)
	require.NoError(t, err)
	preview, err := s.CreatePreviewPermissions(inst)
	require.NoError(t, err)
	previewCode, shortCode := preview.Codes["bob@old.example"], preview.ShortCodes["bob@old.example"]
	require.NotEmpty(t, previewCode)
	catchDriveMemberChanges(t, inst, s.SID)

	require.NoError(t, ChangeDriveMemberEmail(inst, s.SID, bob, "bob@new.example"))
	interact, err := permission.GetForShareInteract(inst, s.SID)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"index:1": first, "index:2": second}, interact.Codes)
	stored, err := FindSharing(inst, s.SID)
	require.NoError(t, err)
	for i, code := range map[int]string{1: first, 2: second} {
		m, err := stored.FindMemberByInteractCode(inst, code)
		require.NoError(t, err, "the code of entry %d finds it", i)
		require.Same(t, &stored.Members[i], m)
		got, err := stored.GetInteractCode(inst, &stored.Members[i], i)
		require.NoError(t, err)
		require.Equal(t, code, got, "entry %d gets its own code", i)
	}
	preview, err = stored.CreatePreviewPermissions(inst)
	require.NoError(t, err)
	require.Equal(t, previewCode, preview.Codes["bob@new.example"])
	require.Equal(t, shortCode, preview.ShortCodes["bob@new.example"])

	// The second entry goes: its code alone goes with it.
	require.NoError(t, stored.RemoveInteractPermissionsForAMember(inst, &stored.Members[2], 2))
	m, err := stored.FindMemberByInteractCode(inst, first)
	require.NoError(t, err, "the code of the first entry stays")
	require.Same(t, &stored.Members[1], m)
	_, err = stored.FindMemberByInteractCode(inst, second)
	require.ErrorIs(t, err, ErrMemberNotFound)

	// A code is made of its key and its second: invited again later.
	for start := time.Now().Unix(); time.Now().Unix() == start; {
		time.Sleep(50 * time.Millisecond)
	}
	stored.Members = append(stored.Members, Member{Status: MemberStatusMailNotSent, Email: "bob@old.example"})
	stored.Credentials = append(stored.Credentials, Credentials{})
	require.NoError(t, couchdb.UpdateDoc(inst, stored))
	again, err := stored.GetInteractCode(inst, &stored.Members[3], 3)
	require.NoError(t, err)
	require.NotContains(t, []string{first, second}, again, "the former address gets a code of its own")
	require.NoError(t, stored.RemoveInteractPermissionsForAMember(inst, &stored.Members[1], 1))
	_, err = stored.FindMemberByInteractCode(inst, first)
	require.ErrorIs(t, err, ErrMemberNotFound, "the code of a removed entry is gone")
	interact, err = permission.GetForShareInteract(inst, s.SID)
	require.NoError(t, err)
	require.Equal(t, again, interact.Codes["bob@old.example"])
}

// The interact code of an entry is its own, also when another entry of the
// same person comes after it.
func TestTheInteractCodeOfAnEntryLeadsToIt(t *testing.T) {
	config.UseTestFile(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	s := createDriveSharingForGroupTest(t, inst, "Own codes")
	s.Members = append(s.Members,
		Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@example.com"},
		Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@example.com", ReadOnly: true},
	)
	s.Credentials = []Credentials{{}, {}}
	require.NoError(t, couchdb.UpdateDoc(inst, s))
	for _, i := range []int{2, 1} {
		code, err := s.InteractCodeOfMember(inst, &s.Members[i])
		require.NoError(t, err)
		m, err := s.FindMemberByInteractCode(inst, code)
		require.NoError(t, err)
		require.Same(t, &s.Members[i], m, "the code of entry %d", i)
	}
}

// An entry stored under an alias of the domain of Bob takes the e-mail. An
// entry invited by its address alone takes it too, and is told as an
// addition with the removal of its row without e-mail.
func TestTheEntriesOfAnAliasAndWithoutEmailTakeTheEmail(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	s := createDriveSharingForGroupTest(t, inst, "Aliases")
	s.Members = append(s.Members,
		Member{Status: MemberStatusReady, Instance: "https://bob.alias.example", Email: "bob@old.example"},
		Member{Status: MemberStatusReady, Instance: "https://carol.cozy.tools"},
	)
	s.Credentials = []Credentials{{}, {}}
	require.NoError(t, couchdb.UpdateDoc(inst, s))
	told, _ := catchDriveMemberChanges(t, inst, s.SID)

	aliased := &instance.Instance{Domain: "bob.cozy.tools", DomainAliases: []string{"bob.alias.example"}}
	require.NoError(t, ChangeDriveMemberEmail(inst, s.SID, aliased, "bob@new.example"))
	require.Equal(t, []emailChange{{"updated", "bob@new.example", "bob@old.example"}}, *told)

	*told = nil
	carol := &instance.Instance{Domain: "carol.cozy.tools"}
	require.NoError(t, ChangeDriveMemberEmail(inst, s.SID, carol, "carol@example.net"))
	stored, err := FindSharing(inst, s.SID)
	require.NoError(t, err)
	require.Equal(t, "bob@new.example", stored.Members[1].Email)
	require.Equal(t, "carol@example.net", stored.Members[2].Email)
	require.ElementsMatch(t, []emailChange{{"removed", "", ""}, {"added", "carol@example.net", ""}}, *told)
}

// A drive the instance does not own, or without member events, is left to
// its owner: nothing changes there.
func TestTheEmailOfAMemberChangesOnlyInADriveTheInstanceOwns(t *testing.T) {
	config.UseTestFile(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	s := createDriveSharingForGroupTest(t, inst, "Not owned")
	s.Owner = false
	s.Members = append(s.Members, Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@old.example"})
	s.Credentials = []Credentials{{}}
	require.NoError(t, couchdb.UpdateDoc(inst, s))

	require.NoError(t, ChangeDriveMemberEmail(inst, s.SID, bob, "bob@new.example"))
	stored, err := FindSharing(inst, s.SID)
	require.NoError(t, err)
	require.Equal(t, "bob@old.example", stored.Members[1].Email)
}

// Without member events, the e-mail still changes, untold.
func TestTheEmailOfAMemberChangesWithoutMemberEvents(t *testing.T) {
	config.UseTestFile(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	s := createDriveSharingForGroupTest(t, inst, "Untold")
	s.Members = append(s.Members, Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@old.example"})
	s.Credentials = []Credentials{{}}
	require.NoError(t, couchdb.UpdateDoc(inst, s))
	told, traced := catchDriveMemberChanges(t, inst, s.SID)

	require.NoError(t, ChangeDriveMemberEmail(inst, s.SID, bob, "bob@new.example"))
	stored, err := FindSharing(inst, s.SID)
	require.NoError(t, err)
	require.Equal(t, "bob@new.example", stored.Members[1].Email)
	require.Empty(t, *told)
	require.Empty(t, *traced)
}

// The owner of the drive changes her e-mail: Members[0] takes it, once.
func TestTheOwnerOfADriveWhoChangesHerEmailKeepsIt(t *testing.T) {
	config.UseTestFile(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	s := createDriveSharingForGroupTest(t, inst, "Owner")

	changed, err := ChangeDriveOwnerEmail(inst, s.SID, "alice@new.example")
	require.NoError(t, err)
	require.NotNil(t, changed)
	stored, err := FindSharing(inst, s.SID)
	require.NoError(t, err)
	require.Equal(t, "alice@new.example", stored.Members[0].Email)
	require.Equal(t, MemberStatusOwner, stored.Members[0].Status)

	changed, err = ChangeDriveOwnerEmail(inst, s.SID, "ALICE@new.example")
	require.NoError(t, err)
	require.NotNil(t, changed, "the drive is read again for its state")
	again, err := FindSharing(inst, s.SID)
	require.NoError(t, err)
	require.Equal(t, stored.Rev(), again.Rev(), "nothing written again")
}
