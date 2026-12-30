package sharing

import (
	"slices"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

// requireOneCodePerEntry checks the codes of the drive: a code is under one
// key, it leads to one entry, its own, and the given entries have none.
func requireOneCodePerEntry(t *testing.T, inst *instance.Instance, sid string, own map[int]string, without ...string) {
	t.Helper()
	s, err := FindSharing(inst, sid)
	require.NoError(t, err)
	interact, err := permission.GetForShareInteract(inst, sid)
	require.NoError(t, err)
	keys := map[string]int{}
	for _, code := range interact.Codes {
		keys[code]++
	}
	for code, n := range keys {
		require.Equal(t, 1, n, "the code %s is under one key", code)
	}
	for i, code := range own {
		m, err := s.FindMemberByInteractCode(inst, code)
		require.NoError(t, err, "the code of entry %d leads to an entry", i)
		require.Same(t, &s.Members[i], m, "the code of entry %d leads to it", i)
		got, err := s.memberInteractCode(inst, &s.Members[i])
		require.NoError(t, err)
		require.Equal(t, code, got, "entry %d is delivered its code", i)
	}
	for _, code := range without {
		require.Zero(t, keys[code], "a removed code is under no key")
	}
}

// ignoreDriveMemberChanges sets the hooks of the member changes to tell
// nothing: these tests read the codes only.
func ignoreDriveMemberChanges(t *testing.T) {
	t.Helper()
	OnDriveMemberChange = func(*instance.Instance, *Sharing, MemberChange, Member, string, time.Time, time.Time) {}
	WriteDriveMemberTrace = func(*instance.Instance, *Sharing, MemberChange, Member, string, time.Time) error { return nil }
	t.Cleanup(func() { OnDriveMemberChange, WriteDriveMemberTrace = nil, nil })
}

func codesDrive(t *testing.T, inst *instance.Instance, name string, members ...Member) *Sharing {
	t.Helper()
	s := createDriveSharingForGroupTest(t, inst, name)
	s.Members = append(s.Members, members...)
	s.Credentials = make([]Credentials, len(members))
	require.NoError(t, couchdb.UpdateDoc(inst, s))
	return s
}

// An address invited alone before Bob's entry is the one he moves to: his
// code stays his, and the address gets a code of its own when it accepts.
func TestAnAddressInvitedBeforeTheNewEmailKeepsItsOwnCode(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	s := codesDrive(t, inst, "Invited before",
		Member{Status: MemberStatusMailNotSent, Email: "bob@new.example"},
		Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@old.example", ReadOnly: true},
	)
	code, err := s.GetInteractCode(inst, &s.Members[2], 2)
	require.NoError(t, err)
	ignoreDriveMemberChanges(t)

	require.NoError(t, ChangeDriveMemberEmail(inst, s.SID, bob, "bob@new.example"))
	requireOneCodePerEntry(t, inst, s.SID, map[int]string{2: code})

	stored, err := FindSharing(inst, s.SID)
	require.NoError(t, err)
	stored.Members[1].Status = MemberStatusReady
	stored.Members[1].Instance = "https://bob.cozy.tools"
	require.NoError(t, couchdb.UpdateDoc(inst, stored))
	invited, err := stored.GetInteractCode(inst, &stored.Members[1], 1)
	require.NoError(t, err)
	require.NotEqual(t, code, invited)
	requireOneCodePerEntry(t, inst, s.SID, map[int]string{1: invited, 2: code})
}

// An entry of Bob already under the new e-mail comes after the one that
// moves: each keeps its code.
func TestAnEntryAlreadyUnderTheNewEmailKeepsItsCode(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	s := codesDrive(t, inst, "Already there",
		Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@old.example", ReadOnly: true},
		Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@new.example"},
	)
	moved, err := s.GetInteractCode(inst, &s.Members[1], 1)
	require.NoError(t, err)
	there, err := s.GetInteractCode(inst, &s.Members[2], 2)
	require.NoError(t, err)
	ignoreDriveMemberChanges(t)

	require.NoError(t, ChangeDriveMemberEmail(inst, s.SID, bob, "bob@new.example"))
	requireOneCodePerEntry(t, inst, s.SID, map[int]string{1: moved, 2: there})
}

// After the change, the paths that read or make the codes find the code of
// the entry and make no second one.
func TestTheCodeOfAnEntryThatChangedIsFoundByEveryPath(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	s := codesDrive(t, inst, "Every path",
		Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@old.example"},
	)
	code, err := s.GetInteractCode(inst, &s.Members[1], 1)
	require.NoError(t, err)
	_, err = s.CreatePreviewPermissions(inst)
	require.NoError(t, err)
	ignoreDriveMemberChanges(t)
	require.NoError(t, ChangeDriveMemberEmail(inst, s.SID, bob, "bob@new.example"))

	stored, err := FindSharing(inst, s.SID)
	require.NoError(t, err)
	got, err := stored.GetInteractCode(inst, &stored.Members[1], 1)
	require.NoError(t, err)
	require.Equal(t, code, got, "GetInteractCode")
	got, err = stored.InteractCodeOfMember(inst, &stored.Members[1])
	require.NoError(t, err)
	require.Equal(t, code, got, "InteractCodeOfMember")
	codes, err := stored.createInteractCodes(inst, []int{1})
	require.NoError(t, err)
	require.Len(t, codes, 1, "the codes made in one go")
	_, err = stored.CreatePreviewPermissions(inst)
	require.NoError(t, err)

	// A new member is invited, as a new invitation or a group would.
	stored.Members = append(stored.Members, Member{Status: MemberStatusReady, Instance: "https://carol.cozy.tools", Email: "carol@example.com"})
	stored.Credentials = append(stored.Credentials, Credentials{})
	require.NoError(t, couchdb.UpdateDoc(inst, stored))
	codes, err = stored.createInteractCodes(inst, []int{1, 2})
	require.NoError(t, err)
	require.Len(t, codes, 2)
	requireOneCodePerEntry(t, inst, s.SID, map[int]string{1: code, 2: codes["carol@example.com"]})
}

// Bob opens a file of the drive with his code once it is under the index of
// his entry: the opener finds his entry, the one the middleware finds.
func TestAFileIsOpenedWithTheCodeOfAnEntryThatChanged(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	fs := inst.VFS()
	dir := createTree(t, fs, H{"opened/": H{"note.txt": H{}}}, consts.RootDirID)
	file, err := fs.FileByPath(dir.Fullpath + "/note.txt")
	require.NoError(t, err)
	s := codesDrive(t, inst, "Opened",
		Member{Status: MemberStatusMailNotSent, Email: "bob@new.example"},
		Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@old.example"},
	)
	s.Rules[0].Values = []string{dir.ID()}
	require.NoError(t, couchdb.UpdateDoc(inst, s))
	require.NoError(t, s.AddReferenceForSharing(inst, &s.Rules[0]))
	code, err := s.GetInteractCode(inst, &s.Members[2], 2)
	require.NoError(t, err)
	ignoreDriveMemberChanges(t)
	require.NoError(t, ChangeDriveMemberEmail(inst, s.SID, bob, "bob@new.example"))

	stored, err := FindSharing(inst, s.SID)
	require.NoError(t, err)
	byCode, err := stored.FindMemberByInteractCode(inst, code)
	require.NoError(t, err)
	opener := openerWithInteractCode(t, inst, file, stored, code)
	i, m := opener.memberByKey()
	require.Equal(t, 2, i)
	require.Equal(t, byCode.Instance, m.Instance)
	got, err := opener.GetSharecode(0, false)
	require.NoError(t, err)
	require.Equal(t, code, got)
}

// The preview code of Bob takes the new e-mail when it is free; when an
// address invited before holds it, his former one goes.
func TestThePreviewCodeOfAnEntryThatChanged(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	for name, invited := range map[string]bool{"free": false, "held": true} {
		t.Run(name, func(t *testing.T) {
			members := []Member{{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@old.example"}}
			if invited {
				members = append([]Member{{Status: MemberStatusMailNotSent, Email: "bob@new.example"}}, members...)
			}
			s := codesDrive(t, inst, "Preview "+name, members...)
			preview, err := s.CreatePreviewPermissions(inst)
			require.NoError(t, err)
			former, held := preview.Codes["bob@old.example"], preview.Codes["bob@new.example"]
			ignoreDriveMemberChanges(t)

			require.NoError(t, ChangeDriveMemberEmail(inst, s.SID, bob, "bob@new.example"))
			preview, err = permission.GetForSharePreview(inst, s.SID)
			require.NoError(t, err)
			require.NotContains(t, preview.Codes, "bob@old.example")
			require.NotContains(t, preview.ShortCodes, "bob@old.example")
			if invited {
				require.Equal(t, held, preview.Codes["bob@new.example"])
			} else {
				require.Equal(t, former, preview.Codes["bob@new.example"])
			}
		})
	}
}

// A stop after the codes are written and before the drive is saved: the
// owner removes Bob, then the change is replayed. Bob has no code left.
func TestAnEntryRemovedBeforeTheSaveOfAChangeHasNoCodeLeft(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	s := codesDrive(t, inst, "Removed",
		Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@old.example"},
	)
	code, err := s.GetInteractCode(inst, &s.Members[1], 1)
	require.NoError(t, err)
	ignoreDriveMemberChanges(t)
	after := &Sharing{Members: slices.Clone(s.Members)}
	after.Members[1].Email = "bob@new.example"
	require.NoError(t, keepCodesOnTheirEntries(inst, s, after))

	require.NoError(t, s.RemoveInteractPermissionsForAMember(inst, &s.Members[1], 1))
	s.Members[1].Status = MemberStatusRevoked
	require.NoError(t, couchdb.UpdateDoc(inst, s))
	require.NoError(t, ChangeDriveMemberEmail(inst, s.SID, bob, "bob@new.example"))
	requireOneCodePerEntry(t, inst, s.SID, nil, code)
	_, err = s.FindMemberByInteractCode(inst, code)
	require.Error(t, err)
}

// The change stops after each of its writes, then is replayed: the codes end
// as one per entry, each its own.
func TestAChangeReplayedAfterEachStopKeepsOneCodePerEntry(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	for _, stop := range []string{"after the interact codes", "after the preview codes", "after the save", "at the end"} {
		t.Run(stop, func(t *testing.T) {
			s := codesDrive(t, inst, "Stop "+stop,
				Member{Status: MemberStatusMailNotSent, Email: "bob@new.example"},
				Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@old.example"},
				Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@alias.example", ReadOnly: true},
			)
			own := map[int]string{}
			for _, i := range []int{2, 3} {
				code, err := s.GetInteractCode(inst, &s.Members[i], i)
				require.NoError(t, err)
				own[i] = code
			}
			_, err := s.CreatePreviewPermissions(inst)
			require.NoError(t, err)
			ignoreDriveMemberChanges(t)

			after := &Sharing{Members: slices.Clone(s.Members)}
			after.Members[2].Email, after.Members[3].Email = "bob@new.example", "bob@new.example"
			switch stop {
			case "after the interact codes":
				require.NoError(t, keepInteractCodesOnTheirEntries(inst, s, after))
			case "after the preview codes":
				require.NoError(t, keepCodesOnTheirEntries(inst, s, after))
			case "after the save":
				require.NoError(t, keepCodesOnTheirEntries(inst, s, after))
				s.Members = after.Members
				require.NoError(t, couchdb.UpdateDoc(inst, s))
			case "at the end":
				require.NoError(t, ChangeDriveMemberEmail(inst, s.SID, bob, "bob@new.example"))
			}
			requireOneCodePerEntry(t, inst, s.SID, own)
			require.NoError(t, ChangeDriveMemberEmail(inst, s.SID, bob, "bob@new.example"))
			requireOneCodePerEntry(t, inst, s.SID, own)
			preview, err := permission.GetForSharePreview(inst, s.SID)
			require.NoError(t, err)
			require.NotContains(t, preview.Codes, "bob@old.example")
			require.NotContains(t, preview.Codes, "bob@alias.example")
		})
	}
}

// Two entries of Bob share his e-mail and a single code under it, as written
// before the keys of their own. The removal of the second entry takes the
// code away, also once the code has moved with a change of e-mail.
func TestTheRemovalOfAnEntryTakesTheCodeItShares(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	for name, change := range map[string]bool{"as written": false, "after a change": true} {
		t.Run(name, func(t *testing.T) {
			s := codesDrive(t, inst, "Shared "+name,
				Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@old.example"},
				Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@old.example", ReadOnly: true},
			)
			code, err := s.GetInteractCode(inst, &s.Members[1], 1)
			require.NoError(t, err)
			interact, err := permission.GetForShareInteract(inst, s.SID)
			require.NoError(t, err)
			require.Equal(t, map[string]string{"bob@old.example": code}, interact.Codes)
			ignoreDriveMemberChanges(t)
			if change {
				require.NoError(t, ChangeDriveMemberEmail(inst, s.SID, bob, "bob@new.example"))
			}

			stored, err := FindSharing(inst, s.SID)
			require.NoError(t, err)
			require.NoError(t, stored.RemoveInteractPermissionsForAMember(inst, &stored.Members[2], 2))
			requireOneCodePerEntry(t, inst, s.SID, nil, code)
		})
	}
}
