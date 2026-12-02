// Package driveevents publishes on RabbitMQ what happens to the files that
// point to a document of another app, and to the members and links of the
// sharings, as CloudEvents on the activity exchange. Each event is carried by
// a job: the job system is the outbox, and a job keeps the id of its event
// across retries, so a consumer can drop the duplicates.
package driveevents

import (
	"fmt"
	"slices"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/gofrs/uuid/v5"
)

// WorkerType is the type of the jobs publishing the events.
const WorkerType = "drive-events"

// ExternalIDKey is the metadata key that makes a file a pointer to a document
// of another app. Only those files have events: the bus is not flooded by
// every upload.
const ExternalIDKey = "externalId"

// ExternalRoleKey is the metadata key of the role of the owner of the instance
// on the external document.
const ExternalRoleKey = "externalRole"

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

func init() {
	job.AddWorker(&job.WorkerConfig{
		WorkerType:  WorkerType,
		Concurrency: 1,
		// 5 s, 10 s, 20 s... : the last try comes about 40 minutes after the
		// first one, long enough to outlast a restart of RabbitMQ.
		MaxExecCount: 10,
		RetryDelay:   5 * time.Second,
		Reserved:     true,
		Timeout:      time.Minute,
		WorkerFunc:   work,
	})
	vfs.FileChanged = fileChanged
	vfs.DirChanged = dirChanged
	permission.LinkChanged = linkChanged
}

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
// that drive, so that a consumer gives them the file at once (MOV-22). The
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

func work(ctx *job.TaskContext) error {
	var event rabbitmq.CloudEvent
	if err := ctx.UnmarshalMessage(&event); err != nil {
		return err
	}
	event.TwakeOrg = ctx.Instance.OrgID
	if ctx.Publisher == nil {
		return nil
	}
	return ctx.Publisher.Publish(ctx, rabbitmq.ActivityRequest(ctx.Instance.ContextName, event))
}

// Emit pushes the job publishing an event, and logs a failure: the write it
// tells is done.
func Emit(db prefixer.Prefixer, eventType string, data any) {
	_ = Publish(db, eventType, data)
}

// Publish pushes the job publishing an event, and returns the failure, for a
// caller that can be redelivered. The event id is chosen here, once.
func Publish(db prefixer.Prefixer, eventType string, data any) error {
	log := logger.WithDomain(db.DomainName()).WithNamespace("drive-events")
	id, err := uuid.NewV7()
	if err != nil {
		log.Errorf("Cannot emit %s: %s", eventType, err)
		return err
	}
	msg, err := job.NewMessage(rabbitmq.CloudEvent{
		ID:   id.String(),
		Type: eventType,
		Time: time.Now().UTC(),
		Data: data,
	})
	sys := job.SystemUnsafe()
	if sys == nil || !config.GetConfig().RabbitMQ.Enabled {
		return nil // nowhere to publish
	}
	if err == nil {
		_, err = sys.PushJob(db, &job.JobRequest{WorkerType: WorkerType, Message: msg})
	}
	if err != nil {
		// shortcut: the event is lost if the job cannot be pushed right after
		// the write; an outbox written in the same CouchDB update would not lose it
		log.Errorf("Cannot emit %s: %s", eventType, err)
		return err
	}
	log.Infof("Emitted %s %s", eventType, id)
	return nil
}

var emit = Emit

// IsPointer tells if a file points to a document of another app: an
// externalId, and the mime of a pointer.
func IsPointer(doc *vfs.FileDoc) bool {
	if doc == nil || doc.Metadata == nil {
		return false
	}
	id, _ := doc.Metadata[ExternalIDKey].(string)
	return id != "" && IsPointerMime(doc.Mime)
}

// commonMimes are the mimes a file gets from a common extension, or from no
// mime at all: a pointer never has one of them, whatever the list says.
var commonMimes = map[string]bool{"": true, "application/octet-stream": true, "text/plain": true, "application/pdf": true}

// pointerMimes gives the mimes of pointer files of the config, replaced by the tests.
var pointerMimes = func() []string {
	if c := config.GetConfig(); c != nil {
		return c.PointerMimes
	}
	return nil
}

// IsPointerMime tells if a mime is one of the pointer files of the config.
func IsPointerMime(mime string) bool {
	if commonMimes[mime] {
		return false
	}
	// Closed by default: without the list, no file is a pointer
	return slices.Contains(pointerMimes(), mime)
}

func fileChanged(db prefixer.Prefixer, olddoc, newdoc *vfs.FileDoc) {
	if !IsPointer(olddoc) && !IsPointer(newdoc) {
		return
	}
	switch {
	case olddoc == nil && newdoc.MovedFrom() != nil:
		// The source, destroyed, tells the move
	case olddoc == nil:
		if from := newdoc.CopiedFrom(); from != nil {
			emit(db, FileCopied, fileData(db, newdoc, from))
		} else {
			created := fileData(db, newdoc, nil)
			created.CreationProof = newdoc.CreationProof()
			emit(db, FileCreated, created)
		}
	case newdoc == nil:
		if to := olddoc.MovedTo(); to != nil {
			moved := fileData(db, olddoc, nil)
			actor := moved.Actor
			if actor == nil {
				actor = actorOfDomain(to.Instance)
			}
			arrived := &File{ID: to.ID, Instance: to.Instance, DirID: to.DirID, DriveID: to.DriveID, DriveName: driveName(to.Instance, to.DriveID), UpdatedAt: moved.UpdatedAt, Name: olddoc.DocName, Mime: olddoc.Mime, Metadata: olddoc.Metadata, Actor: actor, By: moved.By, Author: moved.Author, From: moved}
			// Published in the stream of the organisation it left: the members of
			// a drive of another organisation stay out of it
			if orgOf(db) == orgOfDomain(to.Instance) {
				withArrivalMembers(arrived, nil)
			}
			emit(db, FileMoved, arrived)
		} else {
			emit(db, FileDestroyed, fileData(db, olddoc, nil))
		}
	case !olddoc.Trashed && newdoc.Trashed:
		emit(db, FileTrashed, fileData(db, newdoc, nil))
	case olddoc.Trashed && !newdoc.Trashed:
		emit(db, FileRestored, fileData(db, newdoc, nil))
	case olddoc.DirID != newdoc.DirID:
		from := &vfs.FileRef{ID: olddoc.ID(), Instance: db.DomainName(), DirID: olddoc.DirID}
		if DriveOf != nil {
			from.DriveID = DriveOf(db, olddoc)
		}
		data := fileData(db, newdoc, from)
		withArrivalMembers(data, nil)
		emit(db, FileMoved, data)
	case olddoc.DocName != newdoc.DocName || metadataChanged(olddoc.Metadata, newdoc.Metadata):
		updated := fileData(db, newdoc, nil)
		// The name before tells the suffix the stack gave from a rename
		updated.From = &File{ID: olddoc.ID(), Instance: db.DomainName(), Name: olddoc.DocName, UpdatedAt: updated.UpdatedAt}
		emit(db, FileUpdated, updated)
	}
}

func metadataChanged(old, updated vfs.Metadata) bool {
	for _, key := range []string{ExternalIDKey, ExternalRoleKey} {
		if fmt.Sprint(old[key]) != fmt.Sprint(updated[key]) {
			return true
		}
	}
	return false
}

func fileData(db prefixer.Prefixer, doc *vfs.FileDoc, from *vfs.FileRef) *File {
	var driveID, name string
	if DriveOf != nil && !doc.Trashed {
		driveID = DriveOf(db, doc)
		name = driveName(db.DomainName(), driveID)
	}
	return fileDataIn(db, doc, from, driveID, name)
}

func fileDataIn(db prefixer.Prefixer, doc *vfs.FileDoc, from *vfs.FileRef, driveID, driveLabel string) *File {
	domain := db.DomainName()
	// The event is emitted during the write: now is its time
	now := time.Now().UTC()
	f := &File{ID: doc.ID(), Instance: domain, DirID: doc.DirID, Name: doc.DocName, Mime: doc.Mime, Metadata: doc.Metadata, Trashed: doc.Trashed, UpdatedAt: now, DriveID: driveID, DriveName: driveLabel}
	if doc.CozyMetadata != nil {
		for _, entry := range doc.CozyMetadata.UpdatedByApps {
			f.UpdatedByApps = append(f.UpdatedByApps, entry.Slug)
		}
	}
	f.WrittenBy = writtenBy(doc, now)
	f.Actor = actorOf(db)
	f.told(doc.Gesture())
	if from != nil {
		f.From = &File{ID: from.ID, Instance: from.Instance, DirID: from.DirID, DriveID: from.DriveID, UpdatedAt: now}
		if f.From.Instance == "" {
			f.From.Instance = domain
		}
	}
	return f
}

// told names who makes the write.
func (f *File) told(g vfs.Gesture) {
	f.By, f.Author = g.By, nil
	if g.Author != nil {
		f.Author = &Author{Instance: g.Author.Instance, Email: g.Author.Email}
	}
}

func linkChanged(db prefixer.Prefixer, change string, p *permission.Permission) {
	// The files the link shares, and the rights it gives on them: nothing of
	// its rules on other doctypes, or on files named by a selector
	var ids, verbs []string
	seen := map[permission.Verb]bool{}
	for _, rule := range p.Permissions {
		if rule.Type != consts.Files || rule.Selector != "" {
			continue
		}
		for _, id := range rule.Values {
			if id != "" {
				ids = append(ids, id)
			}
		}
		for v := range rule.Verbs {
			if !seen[v] {
				seen[v] = true
				verbs = append(verbs, string(v))
			}
		}
	}
	if len(ids) == 0 {
		return
	}
	types := map[string]string{permission.LinkCreated: LinkCreated, permission.LinkUpdated: LinkUpdated, permission.LinkRevoked: LinkRevoked}
	emit(db, types[change], &Link{PermissionID: p.ID(), Instance: db.DomainName(), FileIDs: ids, Verbs: verbs})
}
