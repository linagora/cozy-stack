package sharing

import (
	"slices"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

// Bob and Dave leave the drive at the same time, each from a copy read before
// the other left: the second save conflicts. Both are revoked, and each
// removal is told once, after its revocation is saved.
func TestTwoMembersWhoLeaveTogetherAreBothRevoked(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	s := createDriveSharingForGroupTest(t, inst, "Leaving together")
	s.Members = append(s.Members,
		Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@cozy.tools"},
		Member{Status: MemberStatusReady, Instance: "https://dave.cozy.tools", Email: "dave@cozy.tools"},
		// Erin stays: the drive is kept.
		Member{Status: MemberStatusReady, Instance: "https://erin.cozy.tools", Email: "erin@cozy.tools"},
	)
	s.Credentials = []Credentials{{}, {}, {}}
	require.NoError(t, couchdb.UpdateDoc(inst, s))
	var told []string
	OnDriveMemberChange = func(_ *instance.Instance, _ *Sharing, change MemberChange, m Member, _, _ time.Time) {
		stored, err := FindSharing(inst, s.SID)
		require.NoError(t, err)
		i := slices.IndexFunc(stored.Members, func(o Member) bool { return o.Email == m.Email })
		require.Equal(t, MemberStatusRevoked, stored.Members[i].Status, "told once saved")
		told = append(told, string(change)+" "+m.Email)
	}
	t.Cleanup(func() { OnDriveMemberChange = nil })

	bobs, err := FindSharing(inst, s.SID)
	require.NoError(t, err)
	daves, err := FindSharing(inst, s.SID)
	require.NoError(t, err)
	require.NoError(t, bobs.RevokeRecipientByNotification(inst, &bobs.Members[1]))
	require.NoError(t, daves.RevokeRecipientByNotification(inst, &daves.Members[2]))

	stored, err := FindSharing(inst, s.SID)
	require.NoError(t, err)
	require.Equal(t, MemberStatusRevoked, stored.Members[1].Status)
	require.Equal(t, MemberStatusRevoked, stored.Members[2].Status)
	require.Equal(t, MemberStatusReady, stored.Members[3].Status)
	require.Equal(t, []string{"removed bob@cozy.tools", "removed dave@cozy.tools"}, told)
}
