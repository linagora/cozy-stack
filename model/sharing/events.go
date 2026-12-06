package sharing

import (
	"github.com/cozy/cozy-stack/pkg/config/config"
	"time"

	"github.com/cozy/cozy-stack/model/driveevents"
	"github.com/cozy/cozy-stack/model/instance"
)

const (
	memberAdded   = driveevents.MemberAdded
	memberUpdated = driveevents.MemberUpdated
	memberRemoved = driveevents.MemberRemoved
)

// emitMember publishes a sharing.member event for m. Only the owner's instance
// publishes: it learns every change of a member, and a recipient's instance
// would publish the same change a second time.
func (s *Sharing) emitMember(inst *instance.Instance, eventType string, m *Member) {
	if !config.PointerPreview() {
		return
	}
	if !s.Owner {
		return
	}
	// A member is named by her instance, or before she has one by the e-mail
	// she was invited with: with neither, nobody could tell whose event it is
	if m.Instance == "" && m.Email == "" {
		inst.Logger().WithNamespace("sharing").Warnf("no event for a member of %s without instance or e-mail", s.SID)
		return
	}
	data := &driveevents.Member{
		SharingID: s.SID,
		Instance:  inst.Domain,
		Owner:     s.Owner,
		Drive:     s.Drive,
		FileIDs:   []string{},
		Name:      s.Description,
		Member:    m.Instance,
		Email:     m.Email,
		ReadOnly:  m.ReadOnly,
		Status:    m.Status,
	}
	if len(s.Members) > 0 {
		data.Sharer = s.Members[0].Instance
	}
	if rule := s.FirstFilesRule(); rule != nil {
		data.FileIDs = rule.Values
	}
	emitEvent(inst, eventType, data)
}

// emitEvent is replaced by the tests.
var emitEvent = driveevents.Emit

// publishEvent is replaced by the tests.
var publishEvent = driveevents.Publish

// EmitDriveState publishes a sharing.drive.state event: the drive and all its
// recipients as the owner holds them now, for a consumer that asked for it.
// The failure to publish is returned: the request can be delivered again. at
// is the time the sharing was read, taken before the read.
func (s *Sharing) EmitDriveState(inst *instance.Instance, at time.Time) error {
	data := &driveevents.DriveState{
		SharingID: s.SID,
		Instance:  inst.Domain,
		Name:      s.Description,
		FileIDs:   []string{},
		Members:   s.driveMembers(inst),
		At:        at.UTC(),
	}
	if rule := s.FirstFilesRule(); rule != nil {
		data.FileIDs = rule.Values
	}
	return publishEvent(inst, driveevents.DriveStateEvent, data)
}

// driveMembers are the members of a drive as its owner holds them, as
// sharing.drive.state and a move into the drive name them.
func (s *Sharing) driveMembers(inst *instance.Instance) []driveevents.DriveMember {
	members := []driveevents.DriveMember{}
	for i, m := range s.Members {
		// The owner of a drive of an organisation is the organisation, not a person
		if i == 0 && inst.IsOrganizationInstance() {
			continue
		}
		email := m.Email
		if i == 0 && email == "" {
			email, _ = inst.SettingsEMail()
		}
		// Named by neither, nobody could tell whose it is
		if m.Instance == "" && email == "" {
			continue
		}
		members = append(members, driveevents.DriveMember{Member: m.Instance, Email: email, ReadOnly: m.ReadOnly, Status: m.Status})
	}
	return members
}

// emitPointersInNewDrive tells that the pointers already in the folder of a
// drive just created are in this drive now.
func (s *Sharing) emitPointersInNewDrive(inst *instance.Instance) {
	if !config.PointerPreview() {
		return
	}
	if !s.HasDirectoryDriveRoot() {
		return
	}
	rootID, err := s.DriveRootID()
	if err != nil {
		return
	}
	root, err := inst.VFS().DirByID(rootID)
	if err != nil {
		return
	}
	after, err := DriveRootsOf(inst)
	if err != nil {
		return
	}
	before := make(map[string]string, len(after))
	for sid, path := range after {
		if sid != s.SID {
			before[sid] = path
		}
	}
	root.MarkGesture(s.gesture)
	if err := driveevents.EmitDriveChanges(inst, root, root.Fullpath, before, after); err != nil {
		inst.Logger().WithNamespace("sharing").Errorf("Cannot tell the pointers of the new drive %s: %s", s.SID, err)
	}
}

// EmitMembers publishes a sharing.member.updated event for every recipient of
// the sharing, as the owner knows them: the initial state of a consumer that
// missed the events, or a resynchronisation.
func (s *Sharing) EmitMembers(inst *instance.Instance) {
	for i := range s.Members {
		if i > 0 {
			s.emitMember(inst, memberUpdated, &s.Members[i])
		}
	}
}
