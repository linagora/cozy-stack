package sharing

import "github.com/cozy/cozy-stack/model/instance"

// MemberChange is what happens to a member of a sharing, for the events of
// the members of a shared drive.
type MemberChange string

const (
	MemberAdded   MemberChange = "added"
	MemberUpdated MemberChange = "updated"
	MemberRemoved MemberChange = "removed"
)

// OnDriveMemberChange is called by the owner of a shared drive once a change
// of a member is saved. The package of the pointers sets it: it publishes the
// change for the side services. A failure there never fails the sharing.
var OnDriveMemberChange func(inst *instance.Instance, s *Sharing, change MemberChange, m Member)

func (s *Sharing) driveMemberChanged(inst *instance.Instance, change MemberChange, m *Member) {
	if s.Owner && s.Drive && OnDriveMemberChange != nil {
		OnDriveMemberChange(inst, s, change, *m)
	}
}
