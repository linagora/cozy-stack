package sharing

import (
	"testing"

	"github.com/cozy/cozy-stack/model/contact"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/orgdirectory"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

// Bob, in the drive by a group of the organization, changes his e-mail: the
// group, propagated again, still finds his entry, whether his card has his
// Cozy URL or his former e-mail only, and invites no one.
func TestAMemberOfAnOrganizationGroupWhoChangesHerEmailStaysInTheDrive(t *testing.T) {
	for name, fqdn := range map[string]string{"card with the Cozy URL": "bob.cozy.tools", "card with the e-mail only": ""} {
		t.Run(name, func(t *testing.T) {
			org, owner := newCentralizedOrgAndMember(t)
			require.NoError(t, orgdirectory.SyncGroupCreated(t.Context(), orgdirectory.GroupCreatedMessage{
				OrganizationID: org.OrgID, ID: "team", Name: "Team",
				Members: []orgdirectory.GroupMember{{Email: "bob@old.example", FirstName: "Bob", WorkplaceFQDN: fqdn}},
			}))
			groupID := orgdirectory.GroupDocID(org.OrgID, "team")
			s := createDriveSharingForGroupTest(t, owner, "Organization group")
			s.OrgDrive = true
			s.Groups = []Group{{ID: groupID, Name: "Team"}}
			s.Members = append(s.Members, Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@old.example",
				OnlyInGroups: true, Groups: []int{0}})
			s.Credentials = []Credentials{{}}
			require.NoError(t, couchdb.UpdateDoc(owner, s))

			require.NoError(t, ChangeDriveMemberEmail(owner, s.SID, bob, "bob@new.example"))
			require.NoError(t, ReconcileOrgGroups(t.Context(), owner, job.OrgGroupsMessage{OrganizationID: org.OrgID, GroupID: groupID, SharingID: s.ID()}, false))
			stored, err := FindSharing(owner, s.SID)
			require.NoError(t, err)
			require.Len(t, stored.Members, 2, "the former e-mail is not invited")
			require.Equal(t, MemberStatusReady, stored.Members[1].Status)
			require.Equal(t, "bob@new.example", stored.Members[1].Email)
		})
	}
}

// The card of the directory of the organization gets the Cozy URL Bob
// accepted from, and the directory replaces it when it tells another one.
func TestTheDirectoryReplacesTheCozyURLGivenToACard(t *testing.T) {
	org, owner := newCentralizedOrgAndMember(t)
	require.NoError(t, orgdirectory.SyncGroupCreated(t.Context(), orgdirectory.GroupCreatedMessage{
		OrganizationID: org.OrgID, ID: "team", Name: "Team",
		Members: []orgdirectory.GroupMember{{Email: "bob@old.example", FirstName: "Bob"}},
	}))
	s := createDriveSharingForGroupTest(t, owner, "Directory card")
	s.OrgDrive = true
	s.Groups = []Group{{ID: orgdirectory.GroupDocID(org.OrgID, "team"), Name: "Team"}}
	s.Members = append(s.Members, Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@old.example",
		OnlyInGroups: true, Groups: []int{0}})
	s.Credentials = []Credentials{{}}
	require.NoError(t, couchdb.UpdateDoc(owner, s))
	card := func() *contact.Contact {
		cards, err := contact.FindAllByEmail(org, "bob@old.example")
		require.NoError(t, err)
		require.Len(t, cards, 1)
		return cards[0]
	}

	require.NoError(t, ChangeDriveMemberEmail(owner, s.SID, bob, "bob@new.example"))
	require.Equal(t, "https://bob.cozy.tools", card().PrimaryCozyURL())

	require.NoError(t, orgdirectory.SyncGroupMembersAdded(t.Context(), orgdirectory.GroupMembersMessage{
		OrganizationID: org.OrgID, ID: "team",
		Members: []orgdirectory.GroupMember{{Email: "bob@old.example", FirstName: "Bob", WorkplaceFQDN: "bob.other.example"}},
	}))
	require.Equal(t, "https://bob.other.example", card().PrimaryCozyURL())
}

// Bob, in the drive by a group of Alice whose card has his former e-mail
// only, changes his e-mail: Alice takes him out of the group, and he leaves
// the drive.
func TestAMemberTakenOutOfTheGroupAfterANewEmailLeavesTheDrive(t *testing.T) {
	config.UseTestFile(t)
	owner := testutils.NewSetup(t, t.Name()).GetTestInstance()
	g := createGroup(t, owner, "Friends")
	card := createContactInGroups(t, owner, "Bob", []string{g.ID()})
	s := createDriveSharingForGroupTest(t, owner, "Own group")
	s.Groups = []Group{{ID: g.ID(), Name: "Friends"}}
	s.Members = append(s.Members, Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@cozy.tools",
		OnlyInGroups: true, Groups: []int{0}})
	s.Credentials = []Credentials{{}}
	require.NoError(t, couchdb.UpdateDoc(owner, s))

	require.NoError(t, ChangeDriveMemberEmail(owner, s.SID, bob, "bob@new.example"))
	card, err := contact.Find(owner, card.ID())
	require.NoError(t, err)
	stored, err := FindSharing(owner, s.SID)
	require.NoError(t, err)
	require.NoError(t, stored.RemoveMemberFromGroup(owner, 0, card))
	stored, err = FindSharing(owner, s.SID)
	require.NoError(t, err)
	require.Equal(t, MemberStatusRevoked, stored.Members[1].Status)
}
