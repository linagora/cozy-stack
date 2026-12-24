package sharing

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/stretchr/testify/require"
)

func TestDriveMemberChangedOnTheOwnerOfADrive(t *testing.T) {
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
}

func TestDriveMemberChangedOnlyForAMemberWhoAccepted(t *testing.T) {
	var changes []MemberChange
	OnDriveMemberChange = func(_ *instance.Instance, _ *Sharing, change MemberChange, _ Member, _ time.Time) {
		changes = append(changes, change)
	}
	t.Cleanup(func() { OnDriveMemberChange = nil })
	s := &Sharing{Owner: true, Drive: true}
	invitee := &Member{Email: "carol@example.com", Status: MemberStatusPendingInvitation}
	revoked := &Member{Instance: "https://bob.example.net", Email: "bob@example.com", Status: MemberStatusRevoked}

	s.driveMemberChanged(nil, MemberUpdated, invitee)
	s.driveMemberRemoved(nil, invitee, false)
	require.Empty(t, changes)
	s.driveMemberRemoved(nil, revoked, true)
	require.Equal(t, []MemberChange{MemberRemoved}, changes)
}
