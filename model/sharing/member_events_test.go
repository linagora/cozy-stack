package sharing

import (
	"testing"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/stretchr/testify/require"
)

func TestDriveMemberChangedOnTheOwnerOfADrive(t *testing.T) {
	var changes []MemberChange
	OnDriveMemberChange = func(_ *instance.Instance, _ *Sharing, change MemberChange, _ Member) {
		changes = append(changes, change)
	}
	t.Cleanup(func() { OnDriveMemberChange = nil })
	m := &Member{Instance: "https://bob.example.net", Email: "bob@example.com"}

	(&Sharing{Owner: true, Drive: true}).driveMemberChanged(nil, MemberAdded, m)
	(&Sharing{Owner: false, Drive: true}).driveMemberChanged(nil, MemberUpdated, m)
	(&Sharing{Owner: true, Drive: false}).driveMemberChanged(nil, MemberRemoved, m)
	require.Equal(t, []MemberChange{MemberAdded}, changes, "only the owner of a drive tells")
}
