package driveevents

import (
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/prefixer"
)

// WorkerType is the type of the jobs publishing the events.
const WorkerType = "drive-events"

// The event types, used as routing keys.
const (
	FileCreated   = "com.twake.drive.file.created.v1"
	FileUpdated   = "com.twake.drive.file.updated.v1"
	FileCopied    = "com.twake.drive.file.copied.v1"
	FileMoved     = "com.twake.drive.file.moved.v1"
	FileTrashed   = "com.twake.drive.file.trashed.v1"
	FileRestored  = "com.twake.drive.file.restored.v1"
	FileDestroyed = "com.twake.drive.file.destroyed.v1"

	MemberAdded     = "com.twake.drive.sharing.member.added.v1"
	MemberUpdated   = "com.twake.drive.sharing.member.updated.v1"
	MemberRemoved   = "com.twake.drive.sharing.member.removed.v1"
	DriveStateEvent = "com.twake.drive.sharing.drive.state.v1"

	LinkCreated = "com.twake.drive.sharing.link.created.v1"
	LinkUpdated = "com.twake.drive.sharing.link.updated.v1"
	LinkRevoked = "com.twake.drive.sharing.link.revoked.v1"
)

// File is a file in the data of the file events.
type File struct {
	ID       string       `json:"id"`
	Instance string       `json:"instance"`
	DirID    string       `json:"dir_id,omitempty"`
	Name     string       `json:"name"`
	Mime     string       `json:"mime,omitempty"`
	Metadata vfs.Metadata `json:"metadata,omitempty"`
	// UpdatedByApps are the slugs of the apps that wrote the file.
	UpdatedByApps []string `json:"updated_by_apps,omitempty"`
	// WrittenBy is the app that made this write, when the file names it:
	// absent for a client that names no app.
	WrittenBy string `json:"written_by,omitempty"`
	// Actor is the owner of the instance, absent on an organization instance.
	Actor *Actor `json:"actor,omitempty"`
	// Author is the member of a shared drive who made the write at its owner,
	// absent for a write of the owner or of the service.
	Author *Author `json:"author,omitempty"`
	// By tells who made the write: the owner of the instance, a member of a
	// drive (the Author), a link, or other. Absent, nobody is named: it is not
	// a gesture of the owner.
	By string `json:"by,omitempty"`
	// CreationProof is the proof of the command that created the file, on the
	// event of that creation only.
	CreationProof string `json:"creation_proof,omitempty"`
	// DriveID is the shared drive of this instance holding the file, if any,
	// and DriveName its name.
	DriveID   string `json:"drive_id,omitempty"`
	DriveName string `json:"drive_name,omitempty"`
	// DriveMembers are the members of the drive a move brings the file into,
	// as sharing.drive.state names them, read at DriveMembersAt. Only on a
	// move into another drive this instance owns.
	DriveMembers   []DriveMember `json:"drive_members,omitempty"`
	DriveMembersAt *time.Time    `json:"drive_members_at,omitempty"`
	Trashed        bool          `json:"trashed"`
	// UpdatedAt is the time of the write the event tells: the date of a
	// gesture, which the consumers compare to keep the latest one.
	UpdatedAt time.Time `json:"updated_at"`
	// From is the file it was copied or moved from.
	From *File `json:"from,omitempty"`
}

// DriveState is the data of a sharing.drive.state event: a shared drive and
// its members, as its owner holds them at At.
type DriveState struct {
	SharingID string        `json:"sharing_id"`
	Instance  string        `json:"instance"`
	Name      string        `json:"name,omitempty"`
	FileIDs   []string      `json:"file_ids"`
	Members   []DriveMember `json:"members"`
	At        time.Time     `json:"at"`
}

// DriveMember is a recipient of a shared drive, in a sharing.drive.state event.
type DriveMember struct {
	// Empty for a member invited by e-mail who has no instance yet: her email names her
	Member   string `json:"member,omitempty"`
	Email    string `json:"email,omitempty"`
	ReadOnly bool   `json:"read_only"`
	Status   string `json:"status"`
}

// Author is a member of a shared drive who writes at its owner: the instance
// of the member, and the email of the member in the sharing.
type Author struct {
	Instance string `json:"instance"`
	Email    string `json:"email,omitempty"`
}

// Actor is the person who owns the instance of a file.
type Actor struct {
	Sub   string `json:"sub"`
	Email string `json:"email,omitempty"`
}

// writtenByWindow is how close to the write the date of an app entry must be
// for that app to have made it.
const writtenByWindow = 2 * time.Second

func actorOf(db prefixer.Prefixer) *Actor {
	if inst, ok := db.(*instance.Instance); ok {
		return actorOfInstance(inst)
	}
	return actorOfDomain(db.DomainName())
}

// actorOfDomain is replaced by the tests.
var actorOfDomain = func(domain string) *Actor {
	inst, err := instance.Get(domain)
	if err != nil {
		return nil
	}
	return actorOfInstance(inst)
}

// orgOfDomain is replaced by the tests.
var orgOfDomain = func(domain string) string {
	inst, err := instance.Get(domain)
	if err != nil {
		return ""
	}
	return inst.OrgID
}

// orgOf is the organisation whose stream the events of the instance go to.
func orgOf(db prefixer.Prefixer) string {
	if inst, ok := db.(*instance.Instance); ok {
		return inst.OrgID
	}
	return orgOfDomain(db.DomainName())
}

func actorOfInstance(inst *instance.Instance) *Actor {
	// An organization instance may carry an oidc_id, but nobody owns it
	if inst.OIDCID == "" || inst.IsOrganizationInstance() {
		return nil
	}
	email, _ := inst.SettingsEMail()
	return &Actor{Sub: inst.OIDCID, Email: email}
}

// writtenBy returns the app whose entry is dated at the write, or "".
func writtenBy(doc *vfs.FileDoc, at time.Time) string {
	if doc.CozyMetadata == nil {
		return ""
	}
	var slug string
	var latest time.Time
	for _, entry := range doc.CozyMetadata.UpdatedByApps {
		if entry.Date.After(latest) {
			slug, latest = entry.Slug, entry.Date
		}
	}
	if slug == "" || at.Sub(latest).Abs() > writtenByWindow {
		return ""
	}
	return slug
}

// DriveOf names the shared drive owned by the instance whose root holds the
// file, or "" outside any drive. Set by the sharing package, which this one
// cannot import.
var DriveOf func(db prefixer.Prefixer, doc *vfs.FileDoc) string

// DriveName gives the name of a shared drive owned by the instance of the
// domain, or "". Set by the sharing package.
var DriveName func(domain, sharingID string) string

func driveName(domain, sharingID string) string {
	if DriveName == nil || sharingID == "" {
		return ""
	}
	return DriveName(domain, sharingID)
}

// DriveMembers gives the members of a shared drive owned by the instance of
// the domain, as sharing.drive.state names them, or nil. Set by the sharing
// package.
var DriveMembers func(domain, sharingID string) []DriveMember

type driveList struct {
	members []DriveMember
	at      time.Time
}

// withArrivalMembers gives a file moved into another drive the members of
// that drive, so that a consumer gives them the file at once. The
// lists read are kept in known, when given, for the other files of a move.
func withArrivalMembers(f *File, known map[string]driveList) {
	if f.From == nil || f.DriveID == "" || f.DriveID == f.From.DriveID || DriveMembers == nil {
		return
	}
	list, ok := known[f.DriveID]
	if !ok {
		list = driveList{at: time.Now().UTC()}
		list.members = DriveMembers(f.Instance, f.DriveID)
		if known != nil {
			known[f.DriveID] = list
		}
	}
	if len(list.members) == 0 {
		return
	}
	f.DriveMembers, f.DriveMembersAt = list.members, &list.at
}

// Member is the data of the sharing.member events.
type Member struct {
	SharingID string   `json:"sharing_id"`
	Instance  string   `json:"instance"`
	Owner     bool     `json:"owner"`
	Sharer    string   `json:"sharer"`
	Drive     bool     `json:"drive"`
	Member    string   `json:"member,omitempty"`
	Email     string   `json:"email,omitempty"`
	ReadOnly  bool     `json:"read_only"`
	Status    string   `json:"status"`
	FileIDs   []string `json:"file_ids"`
	// Name is the description of the sharing: the name of a shared drive.
	Name string `json:"name,omitempty"`
}

// Link is the data of the sharing.link events.
type Link struct {
	PermissionID string   `json:"permission_id"`
	Instance     string   `json:"instance"`
	FileIDs      []string `json:"file_ids"`
	Verbs        []string `json:"verbs"`
}
