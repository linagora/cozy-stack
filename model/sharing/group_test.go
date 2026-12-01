package sharing

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/client/auth"
	"github.com/cozy/cozy-stack/model/contact"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/orgdirectory"
	build "github.com/cozy/cozy-stack/pkg/config"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	_ "github.com/cozy/cozy-stack/worker/mails"
)

func TestGroupColorJSON(t *testing.T) {
	data, err := json.Marshal(Group{
		ID:    "group-id",
		Name:  "Marketing",
		Color: "#22AA55",
	})
	require.NoError(t, err)
	require.JSONEq(t, `{
		"id": "group-id",
		"name": "Marketing",
		"color": "#22AA55",
		"addedBy": 0,
		"read_only": false
	}`, string(data))
}

func TestGroups(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance(&lifecycle.Options{
		Email:      "alice@example.net",
		PublicName: "Alice",
	})

	t.Run("RevokeGroup", func(t *testing.T) {
		now := time.Now()
		friends := createGroup(t, inst, "Friends")
		friends.M["color"] = "#22AA55"
		require.NoError(t, couchdb.UpdateDoc(inst, friends))
		football := createGroup(t, inst, "Football")
		bob := createContactInGroups(t, inst, "Bob", []string{friends.ID()})
		_ = createContactInGroups(t, inst, "Charlie", []string{friends.ID(), football.ID()})
		_ = createContactInGroups(t, inst, "Dave", []string{football.ID()})

		s := &Sharing{
			Active:      true,
			Owner:       true,
			Description: "Just testing groups",
			Members: []Member{
				{Status: MemberStatusOwner, Name: "Alice", Email: "alice@cozy.tools"},
			},
			Rules: []Rule{
				{
					Title:   "Just testing groups",
					DocType: "io.cozy.tests",
					Values:  []string{uuidv7()},
				},
			},
			CreatedAt: now,
			UpdatedAt: now,
		}
		require.NoError(t, couchdb.CreateDoc(inst, s))
		require.NoError(t, s.AddContact(inst, bob.ID(), false))
		require.NoError(t, s.AddGroup(inst, friends.ID(), false))
		require.NoError(t, s.AddGroup(inst, football.ID(), false))

		require.Len(t, s.Members, 4)
		require.Equal(t, s.Members[0].Name, "Alice")
		require.Equal(t, s.Members[1].Name, "Bob")
		assert.False(t, s.Members[1].OnlyInGroups)
		assert.Equal(t, s.Members[1].Groups, []int{0})
		require.Equal(t, s.Members[2].Name, "Charlie")
		assert.True(t, s.Members[2].OnlyInGroups)
		assert.Equal(t, s.Members[2].Groups, []int{0, 1})
		require.Equal(t, s.Members[3].Name, "Dave")
		assert.True(t, s.Members[3].OnlyInGroups)
		assert.Equal(t, s.Members[3].Groups, []int{1})

		require.Len(t, s.Groups, 2)
		require.Equal(t, s.Groups[0].Name, "Friends")
		require.Equal(t, "#22AA55", s.Groups[0].Color)
		assert.False(t, s.Groups[0].Revoked)
		require.Equal(t, s.Groups[1].Name, "Football")
		assert.False(t, s.Groups[1].Revoked)

		require.NoError(t, s.RevokeGroup(inst, 1)) // Revoke the football group

		require.Len(t, s.Members, 4)
		assert.NotEqual(t, s.Members[1].Status, MemberStatusRevoked)
		assert.Equal(t, s.Members[1].Groups, []int{0})
		assert.NotEqual(t, s.Members[2].Status, MemberStatusRevoked)
		assert.Equal(t, s.Members[2].Groups, []int{0})
		assert.Equal(t, s.Members[3].Status, MemberStatusRevoked)
		assert.Empty(t, s.Members[3].Groups)

		require.Len(t, s.Groups, 2)
		assert.False(t, s.Groups[0].Revoked)
		assert.True(t, s.Groups[1].Revoked)

		require.NoError(t, s.RevokeGroup(inst, 0)) // Revoke the fiends group

		require.Len(t, s.Members, 4)
		assert.NotEqual(t, s.Members[1].Status, MemberStatusRevoked)
		assert.Empty(t, s.Members[1].Groups)
		assert.Equal(t, s.Members[2].Status, MemberStatusRevoked)
		assert.Empty(t, s.Members[2].Groups)
		assert.Equal(t, s.Members[3].Status, MemberStatusRevoked)
		assert.Empty(t, s.Members[3].Groups)

		require.Len(t, s.Groups, 2)
		assert.True(t, s.Groups[0].Revoked)
		assert.True(t, s.Groups[1].Revoked)
	})

	t.Run("UpdateGroupMetadata", func(t *testing.T) {
		group := createGroup(t, inst, "Marketing")
		group.M["color"] = "#3367D6"
		require.NoError(t, couchdb.UpdateDoc(inst, group))

		s := &Sharing{
			Active: true,
			Groups: []Group{{
				ID:    group.ID(),
				Name:  group.Name(),
				Color: group.Color(),
			}},
		}
		require.NoError(t, couchdb.CreateDoc(inst, s))

		updated := group.JSONDoc.Clone().(*couchdb.JSONDoc)
		updated.M["name"] = "Brand marketing"
		updated.M["color"] = "#A142F4"
		require.NoError(t, UpdateGroups(inst, job.ShareGroupMessage{RenamedGroup: updated}))

		stored, err := FindSharing(inst, s.ID())
		require.NoError(t, err)
		require.Len(t, stored.Groups, 1)
		require.Equal(t, "Brand marketing", stored.Groups[0].Name)
		require.Equal(t, "#A142F4", stored.Groups[0].Color)

		updated.M["name"] = 42
		updated.M["color"] = "#0F9D58"
		require.NoError(t, UpdateGroups(inst, job.ShareGroupMessage{RenamedGroup: updated}))

		stored, err = FindSharing(inst, s.ID())
		require.NoError(t, err)
		require.Equal(t, "Brand marketing", stored.Groups[0].Name)
		require.Equal(t, "#0F9D58", stored.Groups[0].Color)

		delete(updated.M, "name")
		delete(updated.M, "color")
		require.NoError(t, UpdateGroups(inst, job.ShareGroupMessage{RenamedGroup: updated}))

		stored, err = FindSharing(inst, s.ID())
		require.NoError(t, err)
		require.Equal(t, "Brand marketing", stored.Groups[0].Name)
		require.Empty(t, stored.Groups[0].Color)
	})

	t.Run("UpdateGroups", func(t *testing.T) {
		now := time.Now()
		friends := createGroup(t, inst, "Friends")
		football := createGroup(t, inst, "Football")
		_ = createContactInGroups(t, inst, "Bob", []string{friends.ID()})
		charlie := createContactInGroups(t, inst, "Charlie", []string{football.ID()})
		dave := createContactWithoutEmail(t, inst, "Dave", []string{football.ID()})

		s := &Sharing{
			Active:      true,
			Owner:       true,
			Description: "Just testing groups",
			Members: []Member{
				{Status: MemberStatusOwner, Name: "Alice", Email: "alice@cozy.tools"},
			},
			Rules: []Rule{
				{
					Title:   "Just testing groups",
					DocType: "io.cozy.tests",
					Values:  []string{uuidv7()},
				},
			},
			CreatedAt: now,
			UpdatedAt: now,
		}
		require.NoError(t, s.AddGroup(inst, friends.ID(), false))
		require.NoError(t, s.AddGroup(inst, football.ID(), false))
		perms, err := s.Create(inst)
		require.NoError(t, err)
		require.NoError(t, s.SendInvitations(inst, perms))
		sid := s.ID()

		require.Len(t, s.Members, 4)
		require.Equal(t, s.Members[0].Name, "Alice")
		require.Equal(t, s.Members[1].Name, "Bob")
		assert.True(t, s.Members[1].OnlyInGroups)
		assert.Equal(t, s.Members[1].Groups, []int{0})
		assert.Equal(t, s.Members[1].Status, MemberStatusPendingInvitation)
		require.Equal(t, s.Members[2].Name, "Charlie")
		assert.True(t, s.Members[2].OnlyInGroups)
		assert.Equal(t, s.Members[2].Groups, []int{1})
		assert.Equal(t, s.Members[2].Status, MemberStatusPendingInvitation)
		require.Equal(t, s.Members[3].Name, "Dave")
		assert.True(t, s.Members[3].OnlyInGroups)
		assert.Equal(t, s.Members[3].Groups, []int{1})
		assert.Equal(t, s.Members[3].Status, MemberStatusMailNotSent)

		require.Len(t, s.Groups, 2)
		require.Equal(t, s.Groups[0].Name, "Friends")
		assert.False(t, s.Groups[0].Revoked)
		require.Equal(t, s.Groups[1].Name, "Football")
		assert.False(t, s.Groups[1].Revoked)

		// Charlie is added to the friends group
		msg1 := job.ShareGroupMessage{
			ContactID:   charlie.ID(),
			GroupsAdded: []string{friends.ID()},
		}
		require.NoError(t, UpdateGroups(inst, msg1))

		s = &Sharing{}
		require.NoError(t, couchdb.GetDoc(inst, consts.Sharings, sid, s))

		require.Len(t, s.Members, 4)
		require.Equal(t, s.Members[0].Name, "Alice")
		require.Equal(t, s.Members[1].Name, "Bob")
		assert.True(t, s.Members[1].OnlyInGroups)
		assert.Equal(t, s.Members[1].Groups, []int{0})
		require.Equal(t, s.Members[2].Name, "Charlie")
		assert.True(t, s.Members[2].OnlyInGroups)
		assert.Equal(t, s.Members[2].Groups, []int{0, 1})
		require.Equal(t, s.Members[3].Name, "Dave")
		assert.True(t, s.Members[3].OnlyInGroups)
		assert.Equal(t, s.Members[3].Groups, []int{1})

		// Replaying the same group addition must not duplicate the group index,
		// rotate credentials, resend invitations, or update the sharing.
		revAfterFirstAddition := s.Rev()
		credentialsAfterFirstAddition := append([]Credentials(nil), s.Credentials...)
		require.NoError(t, UpdateGroups(inst, msg1))

		s = &Sharing{}
		require.NoError(t, couchdb.GetDoc(inst, consts.Sharings, sid, s))
		require.Equal(t, revAfterFirstAddition, s.Rev())
		require.Equal(t, credentialsAfterFirstAddition, s.Credentials)
		assert.Equal(t, []int{0, 1}, s.Members[2].Groups)

		// Charlie is removed of the football group
		msg2 := job.ShareGroupMessage{
			ContactID:     charlie.ID(),
			GroupsRemoved: []string{football.ID()},
		}
		require.NoError(t, UpdateGroups(inst, msg2))

		s = &Sharing{}
		require.NoError(t, couchdb.GetDoc(inst, consts.Sharings, sid, s))

		require.Len(t, s.Members, 4)
		require.Equal(t, s.Members[0].Name, "Alice")
		require.Equal(t, s.Members[1].Name, "Bob")
		assert.True(t, s.Members[1].OnlyInGroups)
		assert.Equal(t, s.Members[1].Groups, []int{0})
		require.Equal(t, s.Members[2].Name, "Charlie")
		assert.True(t, s.Members[2].OnlyInGroups)
		assert.Equal(t, s.Members[2].Groups, []int{0})
		require.Equal(t, s.Members[3].Name, "Dave")
		assert.True(t, s.Members[3].OnlyInGroups)
		assert.Equal(t, s.Members[3].Groups, []int{1})

		// Email address is added for Dave, and an invitation can now be sent
		addEmailToContact(t, inst, dave)
		msg3 := job.ShareGroupMessage{
			ContactID:       dave.ID(),
			BecomeInvitable: true,
		}
		require.NoError(t, UpdateGroups(inst, msg3))

		s = &Sharing{}
		require.NoError(t, couchdb.GetDoc(inst, consts.Sharings, sid, s))

		require.Len(t, s.Members, 4)
		require.Equal(t, s.Members[0].Name, "Alice")
		require.Equal(t, s.Members[1].Name, "Bob")
		assert.True(t, s.Members[1].OnlyInGroups)
		assert.Equal(t, s.Members[1].Groups, []int{0})
		assert.Equal(t, s.Members[1].Status, MemberStatusPendingInvitation)
		require.Equal(t, s.Members[2].Name, "Charlie")
		assert.True(t, s.Members[2].OnlyInGroups)
		assert.Equal(t, s.Members[2].Groups, []int{0})
		assert.Equal(t, s.Members[1].Status, MemberStatusPendingInvitation)
		require.Equal(t, s.Members[3].Name, "Dave")
		assert.True(t, s.Members[3].OnlyInGroups)
		assert.Equal(t, s.Members[3].Groups, []int{1})
		assert.Equal(t, s.Members[3].Status, MemberStatusPendingInvitation)

		// A share-group job that runs after the revocation of the football
		// group must not bring Dave back
		s.Members[1].Status = MemberStatusReady // Keeps the sharing active
		require.NoError(t, s.RevokeGroup(inst, 1))
		require.Equal(t, MemberStatusRevoked, s.Members[3].Status)
		require.NoError(t, UpdateGroups(inst, job.ShareGroupMessage{
			ContactID:   dave.ID(),
			GroupsAdded: []string{football.ID()},
		}))

		s = &Sharing{}
		require.NoError(t, couchdb.GetDoc(inst, consts.Sharings, sid, s))
		require.True(t, s.Active)
		assert.Equal(t, MemberStatusRevoked, s.Members[3].Status)
		assert.Empty(t, s.Members[3].Groups)
	})

	t.Run("RemoveLastDriveGroupMemberKeepsSharing", func(t *testing.T) {
		now := time.Now()
		team := createGroup(t, inst, "Drive Team")
		alice := createContactInGroups(t, inst, "DriveAlice", []string{team.ID()})

		s := &Sharing{
			Active:      true,
			Owner:       true,
			Drive:       true,
			Description: "Just testing drive groups",
			Members: []Member{
				{Status: MemberStatusOwner, Name: "Alice", Email: "alice@cozy.tools"},
			},
			Rules: []Rule{
				{
					Title:   "Just testing drive groups",
					DocType: consts.Files,
					Values:  []string{uuidv7()},
				},
			},
			CreatedAt: now,
			UpdatedAt: now,
		}
		require.NoError(t, couchdb.CreateDoc(inst, s))
		sid := s.SID
		require.NoError(t, s.AddGroup(inst, team.ID(), false))
		require.NoError(t, couchdb.UpdateDoc(inst, s))

		require.Len(t, s.Members, 2)
		require.Equal(t, s.Members[1].Name, "DriveAlice")
		assert.True(t, s.Members[1].OnlyInGroups)
		assert.Equal(t, []int{0}, s.Members[1].Groups)

		msg := job.ShareGroupMessage{
			ContactID:     alice.ID(),
			GroupsRemoved: []string{team.ID()},
		}
		require.NoError(t, UpdateGroups(inst, msg))

		s = &Sharing{}
		require.NoError(t, couchdb.GetDoc(inst, consts.Sharings, sid, s))

		require.Len(t, s.Members, 2)
		assert.True(t, s.Active)
		assert.Equal(t, MemberStatusRevoked, s.Members[1].Status)
		assert.Empty(t, s.Members[1].Groups)
		require.Len(t, s.Groups, 1)
		assert.False(t, s.Groups[0].Revoked)
	})

	t.Run("RemoveMemberFromGroupPreservesRemovalAfterConflict", func(t *testing.T) {
		team := createGroup(t, inst, "Conflicting Drive Team")
		otherTeam := createGroup(t, inst, "Remaining Drive Team")
		alice := createContactInGroups(t, inst, "ConflictAlice", []string{team.ID()})

		s := createDriveSharingForGroupTest(t, inst, "Conflicting group removal")
		s.OrgDrive = true
		sid := s.SID
		require.NoError(t, s.AddGroup(inst, team.ID(), false))
		require.NoError(t, s.AddGroup(inst, otherTeam.ID(), false))
		require.NoError(t, couchdb.UpdateDoc(inst, s))

		concurrent := &Sharing{}
		require.NoError(t, couchdb.GetDoc(inst, consts.Sharings, sid, concurrent))
		concurrent.Description = "Updated concurrently"
		require.NoError(t, couchdb.UpdateDoc(inst, concurrent))

		require.NoError(t, s.RemoveMemberFromGroup(inst, 0, alice))

		stored := &Sharing{}
		require.NoError(t, couchdb.GetDoc(inst, consts.Sharings, sid, stored))
		require.Len(t, stored.Members, 2)
		assert.Equal(t, MemberStatusRevoked, stored.Members[1].Status)
		assert.Empty(t, stored.Members[1].Groups)
		assert.Equal(t, "Updated concurrently", stored.Description)
	})

	t.Run("RemoveMemberFromGroupIgnoresEmailCase", func(t *testing.T) {
		teamA := createGroup(t, inst, "Case Team A")
		teamB := createGroup(t, inst, "Case Team B")
		lower := createContactInGroups(t, inst, "CaseBob", []string{teamA.ID()})
		upper := createContactInGroups(t, inst, "CaseBob", []string{teamB.ID()})
		upper.M["email"] = []interface{}{map[string]interface{}{"address": "CaseBob@Cozy.Tools"}}
		require.NoError(t, couchdb.UpdateDoc(inst, upper))

		s := createDriveSharingForGroupTest(t, inst, "Email case in groups")
		require.NoError(t, s.AddGroup(inst, teamA.ID(), false))
		require.NoError(t, s.AddGroup(inst, teamB.ID(), false))
		require.NoError(t, couchdb.UpdateDoc(inst, s))
		require.Len(t, s.Members, 2)
		require.Equal(t, []int{0, 1}, s.Members[1].Groups)

		require.NoError(t, s.RemoveMemberFromGroup(inst, 1, upper))
		assert.Equal(t, []int{0}, s.Members[1].Groups)
		assert.NotEqual(t, MemberStatusRevoked, s.Members[1].Status)

		require.NoError(t, s.RemoveMemberFromGroup(inst, 0, lower))
		assert.Empty(t, s.Members[1].Groups)
		assert.Equal(t, MemberStatusRevoked, s.Members[1].Status)
	})

	t.Run("RemoveMemberFromGroupWithDuplicateMembers", func(t *testing.T) {
		team := createGroup(t, inst, "Duplicate Team")
		bob := createContactInGroups(t, inst, "DuplicateBob", []string{team.ID()})

		// Sharings can have duplicates from when the emails were case-sensitive.
		s := createDriveSharingForGroupTest(t, inst, "Duplicate members")
		s.Groups = []Group{{ID: team.ID(), Name: "Duplicate Team"}}
		s.Members = append(s.Members,
			Member{Status: MemberStatusPendingInvitation, Email: "DuplicateBob@Cozy.Tools"},
			Member{Status: MemberStatusPendingInvitation, Email: "duplicatebob@cozy.tools", OnlyInGroups: true, Groups: []int{0}})
		s.Credentials = []Credentials{{}, {}}
		require.NoError(t, couchdb.UpdateDoc(inst, s))

		require.NoError(t, s.RemoveMemberFromGroup(inst, 0, bob))
		assert.Equal(t, MemberStatusPendingInvitation, s.Members[1].Status, "the direct member is kept")
		assert.Equal(t, MemberStatusRevoked, s.Members[2].Status)
		assert.Empty(t, s.Members[2].Groups)
	})

	t.Run("RevokeLastDriveGroupDeletesSharing", func(t *testing.T) {
		team := createGroup(t, inst, "Drive Group")
		_ = createContactInGroups(t, inst, "DriveGroupAlice", []string{team.ID()})
		s := createDriveSharingForGroupTest(t, inst, "Drive group revoke")
		sid := s.SID
		require.NoError(t, s.AddGroup(inst, team.ID(), false))
		require.NoError(t, couchdb.UpdateDoc(inst, s))

		require.Len(t, s.Members, 2)
		require.Len(t, s.Groups, 1)
		require.NoError(t, s.RevokeGroup(inst, 0))

		deleted := &Sharing{}
		err := couchdb.GetDoc(inst, consts.Sharings, sid, deleted)
		require.Error(t, err)
		assert.True(t, couchdb.IsNotFoundError(err), "expected deleted sharing, got %v", err)
	})

	t.Run("RevokeLastOrgDriveGroupKeepsActiveSharing", func(t *testing.T) {
		team := createGroup(t, inst, "Org Drive Group")
		_ = createContactInGroups(t, inst, "OrgDriveGroupAlice", []string{team.ID()})
		s := createDriveSharingForGroupTest(t, inst, "Org drive group revoke")
		s.OrgDrive = true
		sid := s.SID
		require.NoError(t, s.AddGroup(inst, team.ID(), false))
		require.NoError(t, couchdb.UpdateDoc(inst, s))

		require.Len(t, s.Members, 2)
		require.Len(t, s.Groups, 1)
		require.NoError(t, s.RevokeGroup(inst, 0))

		stored := &Sharing{}
		require.NoError(t, couchdb.GetDoc(inst, consts.Sharings, sid, stored))
		assert.True(t, stored.Active)
		assert.True(t, stored.OrgDrive)
		require.Len(t, stored.Members, 2)
		assert.Equal(t, MemberStatusRevoked, stored.Members[1].Status)
		require.Len(t, stored.Groups, 1)
		assert.True(t, stored.Groups[0].Revoked)

		drives, err := ListDrives(inst)
		require.NoError(t, err)
		found := false
		for _, drive := range drives {
			if drive.SID == sid {
				found = true
				break
			}
		}
		assert.True(t, found)
	})

	t.Run("ReaddGroupWithAnotherRole", func(t *testing.T) {
		team := createGroup(t, inst, "Readd Group")
		_ = createContactInGroups(t, inst, "ReaddAlice", []string{team.ID()})
		s := createDriveSharingForGroupTest(t, inst, "Readd group")
		s.OrgDrive = true
		require.NoError(t, s.AddGroup(inst, team.ID(), true))
		require.NoError(t, couchdb.UpdateDoc(inst, s))
		require.NoError(t, s.RevokeGroup(inst, 0))

		require.NoError(t, s.AddGroup(inst, team.ID(), false))

		require.Len(t, s.Members, 2)
		assert.Equal(t, MemberStatusMailNotSent, s.Members[1].Status)
		assert.False(t, s.Members[1].ReadOnly)
		assert.True(t, s.Members[1].OnlyInGroups)
		assert.Equal(t, []int{1}, s.Members[1].Groups)
	})

	t.Run("RevokeEmptyLastDriveGroupDeletesSharing", func(t *testing.T) {
		team := createGroup(t, inst, "Empty Drive Group")
		s := createDriveSharingForGroupTest(t, inst, "Empty drive group revoke")
		sid := s.SID
		require.NoError(t, s.AddGroup(inst, team.ID(), false))
		require.NoError(t, couchdb.UpdateDoc(inst, s))

		require.Len(t, s.Members, 1)
		require.Len(t, s.Groups, 1)
		require.NoError(t, s.RevokeGroup(inst, 0))

		deleted := &Sharing{}
		err := couchdb.GetDoc(inst, consts.Sharings, sid, deleted)
		require.Error(t, err)
		assert.True(t, couchdb.IsNotFoundError(err), "expected deleted sharing, got %v", err)
	})

	t.Run("RevokeDriveGroupKeepsSharingWhenAnotherGroupRemains", func(t *testing.T) {
		team := createGroup(t, inst, "First Empty Drive Group")
		otherTeam := createGroup(t, inst, "Second Empty Drive Group")
		s := createDriveSharingForGroupTest(t, inst, "Remaining drive group")
		sid := s.SID
		require.NoError(t, s.AddGroup(inst, team.ID(), false))
		require.NoError(t, s.AddGroup(inst, otherTeam.ID(), false))
		require.NoError(t, couchdb.UpdateDoc(inst, s))

		require.Len(t, s.Members, 1)
		require.Len(t, s.Groups, 2)
		require.NoError(t, s.RevokeGroup(inst, 0))

		stored := &Sharing{}
		require.NoError(t, couchdb.GetDoc(inst, consts.Sharings, sid, stored))
		assert.True(t, stored.Active)
		require.Len(t, stored.Groups, 2)
		assert.True(t, stored.Groups[0].Revoked)
		assert.False(t, stored.Groups[1].Revoked)
	})

	t.Run("DeleteGroupRevokesMatchingSharingGroup", func(t *testing.T) {
		team := createGroup(t, inst, "Deleted Drive Group")
		otherTeam := createGroup(t, inst, "Active Drive Group")
		_ = createContactInGroups(t, inst, "DeletedGroupAlice", []string{team.ID()})
		s := createDriveSharingForGroupTest(t, inst, "Deleted sharing group")
		s.OrgDrive = true
		sid := s.SID
		require.NoError(t, s.AddGroup(inst, team.ID(), false))
		require.NoError(t, s.AddGroup(inst, otherTeam.ID(), false))
		require.NoError(t, couchdb.UpdateDoc(inst, s))

		require.NoError(t, UpdateGroups(inst, job.ShareGroupMessage{
			DeletedGroupID: team.ID(),
		}))

		stored := &Sharing{}
		require.NoError(t, couchdb.GetDoc(inst, consts.Sharings, sid, stored))
		assert.True(t, stored.Active)
		require.Len(t, stored.Members, 2)
		assert.Equal(t, MemberStatusRevoked, stored.Members[1].Status)
		assert.Empty(t, stored.Members[1].Groups)
		require.Len(t, stored.Groups, 2)
		assert.True(t, stored.Groups[0].Revoked)
		assert.False(t, stored.Groups[1].Revoked)
	})
}

func createDriveSharingForGroupTest(t *testing.T, inst *instance.Instance, description string) *Sharing {
	t.Helper()
	now := time.Now()
	s := &Sharing{
		Active:      true,
		Owner:       true,
		Drive:       true,
		Description: description,
		Members: []Member{
			{Status: MemberStatusOwner, Name: "Alice", Email: "alice@cozy.tools"},
		},
		Rules: []Rule{
			{
				Title:   description,
				DocType: consts.Files,
				Values:  []string{uuidv7()},
			},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	require.NoError(t, couchdb.CreateDoc(inst, s))
	return s
}

func createGroup(t *testing.T, inst *instance.Instance, name string) *contact.Group {
	t.Helper()
	g := contact.NewGroup()
	g.M["name"] = name
	require.NoError(t, couchdb.CreateDoc(inst, g))
	return g
}

func createContactInGroups(t *testing.T, inst *instance.Instance, contactName string, groupIDs []string) *contact.Contact {
	t.Helper()
	email := strings.ToLower(contactName) + "@cozy.tools"
	mail := map[string]interface{}{"address": email}

	var groups []interface{}
	for _, id := range groupIDs {
		groups = append(groups, map[string]interface{}{
			"_id":   id,
			"_type": consts.Groups,
		})
	}

	c := contact.New()
	c.M["fullname"] = contactName
	c.M["email"] = []interface{}{mail}
	c.M["relationships"] = map[string]interface{}{
		"groups": map[string]interface{}{"data": groups},
	}
	require.NoError(t, couchdb.CreateDoc(inst, c))
	return c
}

func createContactWithoutEmail(t *testing.T, inst *instance.Instance, contactName string, groupIDs []string) *contact.Contact {
	t.Helper()

	var groups []interface{}
	for _, id := range groupIDs {
		groups = append(groups, map[string]interface{}{
			"_id":   id,
			"_type": consts.Groups,
		})
	}

	c := contact.New()
	c.M["fullname"] = contactName
	c.M["relationships"] = map[string]interface{}{
		"groups": map[string]interface{}{"data": groups},
	}
	require.NoError(t, couchdb.CreateDoc(inst, c))
	return c
}

func addEmailToContact(t *testing.T, inst *instance.Instance, c *contact.Contact) {
	t.Helper()

	email := strings.ToLower(c.PrimaryName()) + "@cozy.tools"
	mail := map[string]interface{}{"address": email}
	c.M["email"] = []interface{}{mail}
	require.NoError(t, couchdb.UpdateDoc(inst, c))
}

func TestRevokeGroupIsIdempotent(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance(&lifecycle.Options{
		Email:      "alice@example.net",
		PublicName: "Alice",
	})

	team := createGroup(t, inst, "Idem Team")
	_ = createContactInGroups(t, inst, "IdemAlice", []string{team.ID()})
	s := createDriveSharingForGroupTest(t, inst, "Idempotent group revoke")
	s.OrgDrive = true
	sid := s.SID
	require.NoError(t, s.AddGroup(inst, team.ID(), false))
	require.NoError(t, couchdb.UpdateDoc(inst, s))

	require.NoError(t, s.RevokeGroup(inst, 0))

	stored := &Sharing{}
	require.NoError(t, couchdb.GetDoc(inst, consts.Sharings, sid, stored))
	revBefore := stored.Rev()

	require.NoError(t, stored.RevokeGroup(inst, 0))

	after := &Sharing{}
	require.NoError(t, couchdb.GetDoc(inst, consts.Sharings, sid, after))
	require.Equal(t, revBefore, after.Rev(), "second revoke must not touch the sharing")
	assert.Equal(t, MemberStatusRevoked, after.Members[1].Status)
	require.Len(t, after.Groups, 1)
	assert.True(t, after.Groups[0].Revoked)
}

func TestRevokeGroupInvalidIndex(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance(&lifecycle.Options{
		Email:      "alice@example.net",
		PublicName: "Alice",
	})

	s := createDriveSharingForGroupTest(t, inst, "Invalid index group revoke")
	stored := &Sharing{}
	require.NoError(t, couchdb.GetDoc(inst, consts.Sharings, s.SID, stored))
	revBefore := stored.Rev()

	// The sharing has no group: negative, zero and out-of-range indexes are invalid
	require.ErrorIs(t, stored.RevokeGroup(inst, -1), ErrInvalidGroupIndex)
	require.ErrorIs(t, stored.RevokeGroup(inst, 0), ErrInvalidGroupIndex)
	require.ErrorIs(t, stored.RevokeGroup(inst, 1), ErrInvalidGroupIndex)

	after := &Sharing{}
	require.NoError(t, couchdb.GetDoc(inst, consts.Sharings, s.SID, after))
	require.Equal(t, revBefore, after.Rev(), "an invalid index must not touch the sharing")
}

// TestDelegateRevokeGroup checks that a recipient asking for the revocation
// of one of its groups contacts the sharer with the right request.
func TestDelegateRevokeGroup(t *testing.T) {
	config.UseTestFile(t)

	// safehttp blocks loopback addresses outside dev mode; enable it so the
	// in-memory httptest server is reachable.
	oldBuildMode := build.BuildMode
	build.BuildMode = build.ModeDev
	t.Cleanup(func() { build.BuildMode = oldBuildMode })

	inst := &instance.Instance{Domain: "bob.example.net"}

	newSharing := func(srvURL string) *Sharing {
		now := time.Now()
		return &Sharing{
			SID:    "delegaterevoke",
			Active: true,
			Drive:  true,
			Groups: []Group{{
				ID:      "deleted-team-id",
				Name:    "Deleted Team",
				AddedBy: 1,
			}},
			Members: []Member{
				{Status: MemberStatusOwner, Instance: srvURL},
				{
					Status:   MemberStatusReady,
					Name:     "Bob",
					Email:    "bob@cozy.tools",
					Instance: inst.Domain,
				},
			},
			Credentials: []Credentials{{
				AccessToken: &auth.AccessToken{AccessToken: "test-token"},
			}},
			CreatedAt: now,
			UpdatedAt: now,
		}
	}

	t.Run("RevokesThroughTheSharer", func(t *testing.T) {
		reqCh := make(chan *http.Request, 4)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqCh <- r
			w.WriteHeader(http.StatusNoContent)
		}))
		defer srv.Close()

		s := newSharing(srv.URL)
		require.NoError(t, s.DelegateRevokeGroup(inst, 0))

		require.Len(t, reqCh, 1)
		r := <-reqCh
		assert.Equal(t, http.MethodDelete, r.Method)
		assert.Equal(t, "/sharings/delegaterevoke/groups/0", r.URL.Path)
		assert.Equal(t, "Bearer test-token", r.Header.Get("Authorization"))
	})

	t.Run("FailsOnUnexpectedResponse", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		defer srv.Close()

		s := newSharing(srv.URL)
		require.ErrorIs(t, s.DelegateRevokeGroup(inst, 0), ErrInternalServerError)
	})

	t.Run("DoesNotRefreshOnUnfixableClientError", func(t *testing.T) {
		reqCh := make(chan *http.Request, 4)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqCh <- r
			w.WriteHeader(http.StatusNotFound)
		}))
		defer srv.Close()

		s := newSharing(srv.URL)
		require.Error(t, s.DelegateRevokeGroup(inst, 0))
		// A 404 cannot be fixed by a fresh token: no refresh, no retry.
		require.Len(t, reqCh, 1)
	})
}

// TestRevokeDeletedGroupFromRecipient checks how a recipient reacts to the
// deletion of one of its groups. For org groups of an org drive, the deletion
// is broadcast to every org instance (SyncGroupDeleted), including the owner,
// so the recipient must not delegate the revocation: the owner revokes the
// group on its own and propagates it.
func TestDelegateRemoveMemberFromGroup(t *testing.T) {
	config.UseTestFile(t)

	// safehttp blocks loopback addresses outside dev mode; enable it so the
	// in-memory httptest server is reachable.
	oldBuildMode := build.BuildMode
	build.BuildMode = build.ModeDev
	t.Cleanup(func() { build.BuildMode = oldBuildMode })

	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)

	s := &Sharing{
		SID: "sid",
		Members: []Member{
			{Status: MemberStatusOwner, Instance: srv.URL},
			{Status: MemberStatusReady, Email: "Bob@Cozy.Tools"},
			{Status: MemberStatusReady, Email: "bob@cozy.tools", OnlyInGroups: true, Groups: []int{0}},
			{Status: MemberStatusReady, Email: "Charlie@Cozy.Tools"},
		},
		Credentials: []Credentials{{
			AccessToken: &auth.AccessToken{AccessToken: "test-token"},
		}},
	}
	remove := func(email string) error {
		path = ""
		c := contact.New()
		c.M["email"] = []interface{}{map[string]interface{}{"address": email}}
		return s.DelegateRemoveMemberFromGroup(&instance.Instance{}, 0, c)
	}

	require.NoError(t, remove("BOB@cozy.tools"))
	assert.Equal(t, "/sharings/sid/groups/0/2", path, "the duplicate in the group is removed")

	require.NoError(t, remove("charlie@cozy.tools"))
	assert.Equal(t, "/sharings/sid/groups/0/3", path, "the group may not be replicated yet")

	require.ErrorIs(t, remove("dave@cozy.tools"), ErrMemberNotFound)
	assert.Empty(t, path)
}

func TestRevokeDeletedGroupFromRecipient(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance(&lifecycle.Options{
		Email:      "bob@example.net",
		PublicName: "Bob",
	})

	// safehttp blocks loopback addresses outside dev mode; enable it so the
	// in-memory httptest server is reachable.
	oldBuildMode := build.BuildMode
	build.BuildMode = build.ModeDev
	t.Cleanup(func() { build.BuildMode = oldBuildMode })

	newOwnerMock := func(t *testing.T) (string, chan *http.Request, func() int) {
		t.Helper()
		reqCh := make(chan *http.Request, 8)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqCh <- r
			w.WriteHeader(http.StatusNoContent)
		}))
		t.Cleanup(srv.Close)
		return srv.URL, reqCh, func() int { return len(reqCh) }
	}

	// FindActive matches every active sharing of the instance, and the setup
	// shares one instance across subtests: keep the group IDs unique per
	// subtest so sharings from other subtests never match.
	newRecipientSharing := func(t *testing.T, srvURL, groupID string, orgDrive bool) *Sharing {
		t.Helper()
		now := time.Now()
		s := &Sharing{
			Active:   true,
			Owner:    false,
			Drive:    true,
			OrgDrive: orgDrive,
			Groups: []Group{{
				ID:      groupID,
				Name:    "Org Team",
				AddedBy: 1,
			}},
			Members: []Member{
				{Status: MemberStatusOwner, Instance: srvURL},
				{
					Status:   MemberStatusReady,
					Name:     "Bob",
					Email:    "bob@cozy.tools",
					Instance: inst.Domain,
				},
			},
			Credentials: []Credentials{{
				AccessToken: &auth.AccessToken{AccessToken: "test-token"},
			}},
			CreatedAt: now,
			UpdatedAt: now,
		}
		require.NoError(t, couchdb.CreateDoc(inst, s))
		return s
	}

	t.Run("SkipsDelegationForOrgGroupsOfOrgDrive", func(t *testing.T) {
		groupID := orgdirectory.GroupDocID("org123", "engineering-1")
		srvURL, _, requestCount := newOwnerMock(t)
		newRecipientSharing(t, srvURL, groupID, true)

		require.NoError(t, UpdateGroups(inst, job.ShareGroupMessage{DeletedGroupID: groupID}))
		assert.Equal(t, 0, requestCount(), "the owner gets the same delete event, no delegation expected")
	})

	t.Run("DelegatesForRegularGroups", func(t *testing.T) {
		srvURL, reqCh, requestCount := newOwnerMock(t)
		s := newRecipientSharing(t, srvURL, "deleted-team-id-2", true)

		require.NoError(t, UpdateGroups(inst, job.ShareGroupMessage{DeletedGroupID: "deleted-team-id-2"}))
		require.Equal(t, 1, requestCount())
		r := <-reqCh
		assert.Equal(t, http.MethodDelete, r.Method)
		assert.Equal(t, "/sharings/"+s.SID+"/groups/0", r.URL.Path)
	})

	t.Run("DelegatesOrgGroupWhenOwnerIsNotInOrg", func(t *testing.T) {
		groupID := orgdirectory.GroupDocID("org123", "engineering-3")
		srvURL, _, requestCount := newOwnerMock(t)
		newRecipientSharing(t, srvURL, groupID, false)

		require.NoError(t, UpdateGroups(inst, job.ShareGroupMessage{DeletedGroupID: groupID}))
		assert.Equal(t, 1, requestCount(), "without OrgDrive the owner has no delete event, delegation needed")
	})

	t.Run("MarksGroupRevokedAfterDelegation", func(t *testing.T) {
		srvURL, _, requestCount := newOwnerMock(t)
		s := newRecipientSharing(t, srvURL, "deleted-team-id-4", true)
		deleteGroup := func() error {
			return UpdateGroups(inst, job.ShareGroupMessage{DeletedGroupID: "deleted-team-id-4"})
		}

		require.NoError(t, deleteGroup())
		require.Equal(t, 1, requestCount())

		stored := &Sharing{}
		require.NoError(t, couchdb.GetDoc(inst, consts.Sharings, s.SID, stored))
		require.Len(t, stored.Groups, 1)
		assert.True(t, stored.Groups[0].Revoked, "a successful delegation must mark the group revoked")

		// A retry of the share-group job must not delegate again.
		require.NoError(t, deleteGroup())
		assert.Equal(t, 1, requestCount(), "the revoked group must not be delegated twice")
	})
}

func TestAddGroupFromOrgInstance(t *testing.T) {
	for _, tc := range []struct {
		name                string
		centralized, common bool
	}{
		{name: "replicated without service"},
		{name: "replicated with service", common: true},
		{name: "centralized without service", centralized: true},
		{name: "centralized with service", centralized: true, common: true},
	} {
		t.Run(tc.name, func(t *testing.T) { testAddGroupFromOrgInstance(t, tc.centralized, tc.common) })
	}
}

func testAddGroupFromOrgInstance(t *testing.T, centralized, common bool) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)

	conf := config.GetConfig()
	previous := conf.Contexts
	conf.Contexts = map[string]interface{}{"groups-on-org": map[string]interface{}{"centralized_org_directory": centralized, "common_contacts": common}}
	t.Cleanup(func() { conf.Contexts = previous })

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	orgID := "ag" + suffix
	orgDomain := "acme-" + suffix + ".example"
	newInstance := func(domain, contextName, email string) *instance.Instance {
		inst, err := lifecycle.Create(&lifecycle.Options{Domain: domain, OrgDomain: orgDomain, OrgID: orgID, ContextName: contextName, Email: email})
		require.NoError(t, err)
		t.Cleanup(func() { _ = lifecycle.Destroy(inst.Domain) })
		return inst
	}
	org := newInstance(orgID+".ag.localhost", "groups-on-org", "")
	alice := newInstance("alice-"+suffix+".ag.localhost", "groups-on-org", "alice@cozy.tools")

	team := contact.NewGroup()
	team.SetID(orgdirectory.GroupDocID(orgID, "team"))
	team.M["name"] = "Team"
	team.M[orgdirectory.DirectoryMetadataKey] = map[string]interface{}{"managed": true}
	require.NoError(t, couchdb.CreateNamedDocWithDB(org, team))
	createContactInGroups(t, org, "Alice", []string{team.ID()})
	createContactInGroups(t, org, "Bob", []string{team.ID()})
	// A stale copy on the member instance, emptied by the cleanup.
	stale := contact.NewGroup()
	stale.SetID(team.ID())
	stale.M["name"] = "Team"
	require.NoError(t, couchdb.CreateNamedDocWithDB(alice, stale))

	s := &Sharing{
		Active: true,
		Owner:  true,
		Members: []Member{
			{Status: MemberStatusOwner, Name: "Alice", Email: "alice@cozy.tools"},
		},
	}
	require.NoError(t, s.AddGroup(alice, team.ID(), false))
	require.Len(t, s.Groups, 1)
	assert.Equal(t, "Team", s.Groups[0].Name)
	require.Len(t, s.Members, 2, "the sharer is not added from the org group")
	assert.Equal(t, "bob@cozy.tools", s.Members[1].Email)
	assert.Equal(t, []int{0}, s.Members[1].Groups)

	// A nested drive created with the group reads it on the org instance too.
	members, err := MembersFromContacts(alice, []string{team.ID()}, nil, false)
	require.NoError(t, err)
	require.Len(t, members, 1, "the sharer is not added from the org group")
	assert.Equal(t, "bob@cozy.tools", members[0].Email)

	own := createGroup(t, alice, "Friends")
	createContactInGroups(t, alice, "Charlie", []string{own.ID()})
	require.NoError(t, s.AddGroup(alice, own.ID(), false))
	require.Len(t, s.Members, 3, "a personal group is still found on the instance")
	assert.Equal(t, "charlie@cozy.tools", s.Members[2].Email)

	// The other groups of the org instance can't be shared by a member.
	admins := createGroup(t, org, "Admins")
	createContactInGroups(t, org, "Dave", []string{admins.ID()})
	unmanaged := contact.NewGroup()
	unmanaged.SetID(orgdirectory.GroupDocID(orgID, "unmanaged"))
	unmanaged.M["name"] = "Unmanaged"
	require.NoError(t, couchdb.CreateNamedDocWithDB(org, unmanaged))
	for _, id := range []string{admins.ID(), unmanaged.ID()} {
		err := s.AddGroup(alice, id, false)
		assert.True(t, couchdb.IsNotFoundError(err), "%s: %v", id, err)
	}

	// Another organization cannot read this directory.
	outside := newInstance("outside-"+suffix+".ag.localhost", "groups-on-org", "")
	outside.OrgID = "other-" + orgID
	_, err = MembersFromContacts(outside, []string{team.ID()}, nil, false)
	assert.True(t, couchdb.IsNotFoundError(err) || couchdb.IsNoDatabaseError(err), "%v", err)

	if centralized {
		require.NoError(t, couchdb.DeleteDoc(org, team))
		_, err = MembersFromContacts(alice, []string{team.ID()}, nil, false)
		assert.True(t, couchdb.IsNotFoundError(err), "do not resurrect deleted groups through stale local copies: %v", err)
	}
}

func TestOrgGroupIncludesEveryRecipient(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	orgID := fmt.Sprintf("large%d", time.Now().UnixNano())
	create := func(domain, email string) *instance.Instance {
		inst, err := lifecycle.Create(&lifecycle.Options{Domain: domain, OrgID: orgID, OrgDomain: orgID + ".example", Email: email})
		require.NoError(t, err)
		t.Cleanup(func() { _ = lifecycle.Destroy(inst.Domain) })
		return inst
	}
	org := create(orgID+".local", "")
	alice := create("alice-"+orgID+".local", "self@example.test")
	group := contact.NewGroup()
	group.SetID(orgdirectory.GroupDocID(orgID, "everyone"))
	group.M["name"] = "Everyone"
	group.M[orgdirectory.DirectoryMetadataKey] = map[string]interface{}{"managed": true, "organizationId": orgID}
	require.NoError(t, couchdb.CreateNamedDocWithDB(org, group))
	var docs []interface{}
	for i := 0; i <= 1000; i++ {
		c := contact.New()
		c.SetID(fmt.Sprintf("member-%04d", i))
		email := fmt.Sprintf("member%04d@example.test", i)
		if i == 0 {
			email = "self@example.test"
		}
		c.M["email"] = []interface{}{map[string]interface{}{"address": email, "primary": true}}
		c.M["relationships"] = map[string]interface{}{"groups": map[string]interface{}{"data": []interface{}{map[string]interface{}{"_id": group.ID(), "_type": consts.Groups}}}}
		docs = append(docs, c)
	}
	require.NoError(t, couchdb.BulkUpdateDocs(org, consts.Contacts, docs, make([]interface{}, len(docs))))
	localGroup := contact.NewGroup()
	localGroup.SetID(group.ID())
	localGroup.M["name"] = "Everyone"
	require.NoError(t, couchdb.CreateNamedDocWithDB(alice, localGroup))
	localDocs := docs[1:]
	for _, doc := range localDocs {
		doc.(*contact.Contact).SetRev("")
	}
	require.NoError(t, couchdb.BulkUpdateDocs(alice, consts.Contacts, localDocs, make([]interface{}, len(localDocs))))
	members, err := MembersFromContacts(alice, []string{group.ID()}, nil, false)
	require.NoError(t, err)
	require.Equal(t, 1000, len(members), "all 1,000 recipients besides the sharer must be included")
}
