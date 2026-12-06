package sharing

import (
	"encoding/json"
	"errors"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/driveevents"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMemberEventsFromTheOwnerOnly(t *testing.T) {
	config.UseTestFile(t)
	var got []string
	emitEvent = func(_ prefixer.Prefixer, eventType string, data any) {
		m := data.(*driveevents.Member)
		got = append(got, eventType+" "+m.Instance+" "+m.Member+" "+m.Status)
	}
	t.Cleanup(func() { emitEvent = driveevents.Emit })

	members := func() []Member {
		return []Member{
			{Status: MemberStatusOwner, Instance: "https://acme.example"},
			{Status: MemberStatusReady, Instance: "https://bob.example"},
		}
	}
	owner := &Sharing{SID: "s1", Owner: true, Drive: true, Members: members()}
	recipient := &Sharing{SID: "s1", Drive: true, Members: members()}
	acme := &instance.Instance{Domain: "acme.example"}
	bob := &instance.Instance{Domain: "bob.example"}

	// The same acceptance, seen by both instances: one event, the owner's
	owner.emitMember(acme, memberAdded, &owner.Members[1])
	recipient.emitMember(bob, memberAdded, &recipient.Members[1])
	owner.EmitMembers(acme)
	recipient.EmitMembers(bob)

	assert.Equal(t, []string{
		driveevents.MemberAdded + " acme.example https://bob.example ready",
		driveevents.MemberUpdated + " acme.example https://bob.example ready",
	}, got)
}

func TestDriveStateNamesTheOwnerAndEveryRecipient(t *testing.T) {
	config.UseTestFile(t)
	var state *driveevents.DriveState
	var eventType string
	var failure error
	publishEvent = func(_ prefixer.Prefixer, typ string, data any) error {
		eventType, state = typ, data.(*driveevents.DriveState)
		return failure
	}
	t.Cleanup(func() { publishEvent = driveevents.Publish })

	s := &Sharing{SID: "s1", Owner: true, Drive: true, Description: "Team", Members: []Member{
		{Status: MemberStatusOwner, Instance: "https://acme.example", Email: "acme@example.net"},
		{Status: MemberStatusReady, Instance: "https://bob.example", Email: "bob@example.net"},
		{Status: MemberStatusMailNotSent, Instance: "https://carol.example", Email: "carol@example.net", ReadOnly: true},
	}, Rules: []Rule{{DocType: "io.cozy.files", Values: []string{"root-1"}}}}
	read := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	require.NoError(t, s.EmitDriveState(&instance.Instance{Domain: "acme.example"}, read))
	failure = errors.New("broker down")
	assert.ErrorIs(t, s.EmitDriveState(&instance.Instance{Domain: "acme.example"}, read), failure, "a failed publication is returned, so that the request is delivered again")

	assert.Equal(t, driveevents.DriveStateEvent, eventType)
	assert.Equal(t, "s1", state.SharingID)
	assert.Equal(t, "acme.example", state.Instance)
	assert.Equal(t, "Team", state.Name)
	assert.Equal(t, []string{"root-1"}, state.FileIDs)
	assert.Equal(t, read, state.At, "the time the sharing was read, not the time of the publication")
	assert.Equal(t, []driveevents.DriveMember{
		{Member: "https://acme.example", Email: "acme@example.net", Status: MemberStatusOwner},
		{Member: "https://bob.example", Email: "bob@example.net", Status: MemberStatusReady},
		{Member: "https://carol.example", Email: "carol@example.net", ReadOnly: true, Status: MemberStatusMailNotSent},
	}, state.Members)
}

// The owner of a drive of an organisation is the organisation, not a person:
// it is no member of the drive for a consumer
func TestDriveStateOfAnOrganisationLeavesTheOrganisationOut(t *testing.T) {
	config.UseTestFile(t)
	var state *driveevents.DriveState
	publishEvent = func(_ prefixer.Prefixer, _ string, data any) error {
		state = data.(*driveevents.DriveState)
		return nil
	}
	t.Cleanup(func() { publishEvent = driveevents.Publish })

	s := &Sharing{SID: "s1", Owner: true, Drive: true, Description: "Team", Members: []Member{
		{Status: MemberStatusOwner, Instance: "https://acme.example", Email: "acme@example.net"},
		{Status: MemberStatusReady, Instance: "https://bob.example", Email: "bob@example.net"},
	}}
	require.NoError(t, s.EmitDriveState(&instance.Instance{Domain: "acme.example", OrgID: "acme"}, time.Now()))
	assert.Equal(t, []driveevents.DriveMember{
		{Member: "https://bob.example", Email: "bob@example.net", Status: MemberStatusReady},
	}, state.Members)
}

// A member invited by e-mail, pending or revoked, has no instance: the state
// names her by her e-mail, with no empty member; one with neither is left out
func TestDriveStateNamesAMemberWithoutInstanceByHerEmail(t *testing.T) {
	config.UseTestFile(t)
	var state *driveevents.DriveState
	publishEvent = func(_ prefixer.Prefixer, _ string, data any) error {
		state = data.(*driveevents.DriveState)
		return nil
	}
	t.Cleanup(func() { publishEvent = driveevents.Publish })

	s := &Sharing{SID: "s1", Owner: true, Drive: true, Members: []Member{
		{Status: MemberStatusOwner, Instance: "https://alice.example", Email: "alice@example.net"},
		{Status: MemberStatusRevoked, Email: "carol@example.net"},
		{Status: MemberStatusMailNotSent},
		{Status: MemberStatusReady, Instance: "https://bob.example", Email: "bob@example.net"},
	}}
	require.NoError(t, s.EmitDriveState(&instance.Instance{Domain: "alice.example"}, time.Now()))
	assert.Equal(t, []driveevents.DriveMember{
		{Member: "https://alice.example", Email: "alice@example.net", Status: MemberStatusOwner},
		{Email: "carol@example.net", Status: MemberStatusRevoked},
		{Member: "https://bob.example", Email: "bob@example.net", Status: MemberStatusReady},
	}, state.Members)
	body, err := json.Marshal(state.Members[1])
	require.NoError(t, err)
	assert.NotContains(t, string(body), `"member"`)
}

// A recipient without instance is named by the e-mail she was invited with; a
// member named by neither has no event, as nobody could tell whose it is
func TestMemberEventsNameARecipientWithoutInstance(t *testing.T) {
	config.UseTestFile(t)
	var got []*driveevents.Member
	emitEvent = func(_ prefixer.Prefixer, _ string, data any) {
		got = append(got, data.(*driveevents.Member))
	}
	t.Cleanup(func() { emitEvent = driveevents.Emit })
	s := &Sharing{SID: "s1", Owner: true, Drive: true, Members: []Member{
		{Status: MemberStatusOwner, Instance: "https://acme.example"},
		{Status: MemberStatusRevoked, Email: "carol@example.net"},
		{Status: MemberStatusMailNotSent, Email: "dave@example.net"},
		{Status: MemberStatusMailNotSent},
	}}
	acme := &instance.Instance{Domain: "acme.example"}
	s.emitMember(acme, memberRemoved, &s.Members[1])
	s.emitMember(acme, memberRemoved, &s.Members[3])
	s.EmitMembers(acme)
	require.Len(t, got, 3)
	for _, e := range got {
		assert.True(t, e.Member != "" || e.Email != "", "a member event names its member")
	}
	assert.Equal(t, []string{"carol@example.net", "carol@example.net", "dave@example.net"}, []string{got[0].Email, got[1].Email, got[2].Email})
}
