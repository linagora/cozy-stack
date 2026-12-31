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
	OnDriveMemberChange = func(_ *instance.Instance, _ *Sharing, change MemberChange, m Member, _ string, _, _ time.Time) {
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

// The writing given back to Bob is saved, then Bob is revoked before the
// grant is told. Read again, the grant finds the revocation and tells
// nothing: dated after the removal, it would give him the writing back in
// the app of the documents.
func TestAGrantOvertakenByARevocationIsNotTold(t *testing.T) {
	config.UseTestFile(t)
	withMemberEvents(t)
	savedSharing = func(inst *instance.Instance, s *Sharing) (*Sharing, error) { return FindSharing(inst, s.SID) }
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	s := createDriveSharingForGroupTest(t, inst, "Granted then revoked")
	s.Members = append(s.Members,
		Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@cozy.tools", ReadOnly: true})
	s.Credentials = []Credentials{{}}
	require.NoError(t, couchdb.UpdateDoc(inst, s))
	told := recordTold(t)
	save := func(change func(*Sharing)) *Sharing {
		t.Helper()
		copied, err := FindSharing(inst, s.SID)
		require.NoError(t, err)
		change(copied)
		require.NoError(t, couchdb.UpdateDoc(inst, copied))
		return copied
	}

	// Still saved: told.
	granted := save(func(c *Sharing) { c.Members[1].ReadOnly = false })
	granted.driveMemberChanged(inst, MemberUpdated, &granted.Members[1])
	require.Equal(t, []toldChange{{MemberUpdated, "bob@cozy.tools", false, MemberStatusReady, "bob.cozy.tools"}}, *told)

	// Revoked since the save: nothing.
	save(func(c *Sharing) { c.Members[1].ReadOnly = true })
	granted = save(func(c *Sharing) { c.Members[1].ReadOnly = false })
	save(func(c *Sharing) { c.Members[1].Status = MemberStatusRevoked })
	granted.driveMemberChanged(inst, MemberUpdated, &granted.Members[1])
	require.Len(t, *told, 1, "an older grant is not told after the revocation")
}
