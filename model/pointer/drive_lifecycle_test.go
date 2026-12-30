package pointer

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/client/auth"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/messaging"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/stretchr/testify/require"
)

// withDriveEvents turns on the events of every shared drive.
func withDriveEvents(t *testing.T) {
	t.Helper()
	withPointerSenders(t)
	conf := config.GetConfig()
	conf.PointerDriveEvents = true
	t.Cleanup(func() { conf.PointerDriveEvents = false })
}

func lifecycleEvents(t *testing.T, inst *instance.Instance, typ string) []eventMessage {
	t.Helper()
	jobs, err := job.GetAllJobs(inst)
	require.NoError(t, err)
	var events []eventMessage
	for _, j := range jobs {
		var msg eventMessage
		if j.WorkerType == WorkerEvents && json.Unmarshal(j.Message, &msg) == nil && msg.Type == typ {
			events = append(events, msg)
		}
	}
	return events
}

// A drive over the member limit, lowered once its members joined, is told
// created with every member.
func TestADriveOverTheMemberLimitIsToldCreatedWithEveryMember(t *testing.T) {
	inst := pointerInstance(t)
	withDriveEvents(t)
	conf := config.GetConfig()
	original := conf.Contexts
	t.Cleanup(func() { conf.Contexts = original })
	conf.Contexts = map[string]interface{}{config.DefaultInstanceContext: map[string]interface{}{"max_members_per_sharing": 1.0}}
	_, root := ownedDrive(t, inst)
	teamDrive(t, inst, root.ID(), sharing.Member{Status: sharing.MemberStatusReady, Email: "carol@example.com", Instance: "https://carol.example"})
	events := lifecycleEvents(t, inst, "com.twake.drive.sharing.drive.created.v1")
	require.Len(t, events, 1)
	require.Equal(t, []driveMember{
		{Member: inst.PageURL("", nil), Email: "alice@example.com", Status: sharing.MemberStatusOwner},
		{Member: "https://carol.example", Email: "carol@example.com", Status: sharing.MemberStatusReady},
	}, events[0].Created.Members)
}

func TestDriveCreatedEvent(t *testing.T) {
	inst := pointerInstance(t)
	withPointerSenders(t)
	_, root := ownedDrive(t, inst)
	member := sharing.Member{Status: sharing.MemberStatusMailNotSent, Email: "carol@example.com"}

	// The drive events are off: nothing is told.
	teamDrive(t, inst, root.ID(), member)
	require.Empty(t, lifecycleEvents(t, inst, "com.twake.drive.sharing.drive.created.v1"))

	withDriveEvents(t)
	s := teamDrive(t, inst, root.ID(), member)
	events := lifecycleEvents(t, inst, "com.twake.drive.sharing.drive.created.v1")
	require.Len(t, events, 1)

	pub := &fakePublisher{}
	sent, err := publishEvent(context.Background(), pub, inst, &events[0])
	require.NoError(t, err)
	require.True(t, sent)
	require.Len(t, pub.requests, 1)
	raw, err := json.Marshal(pub.requests[0].Payload)
	require.NoError(t, err)
	var event struct {
		Type string `json:"type"`
		Time string `json:"time"`
		Data struct {
			SharingID string   `json:"sharing_id"`
			Instance  string   `json:"instance"`
			Name      string   `json:"name"`
			FileIDs   []string `json:"file_ids"`
			RootType  string   `json:"root_type"`
			Members   []map[string]any
			At        string `json:"at"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(raw, &event))
	require.Equal(t, "com.twake.drive.sharing.drive.created.v1", event.Type)
	require.NotEmpty(t, event.Time)
	require.Equal(t, event.Data.At, event.Time)
	require.Equal(t, s.SID, event.Data.SharingID)
	require.Equal(t, inst.Domain, event.Data.Instance)
	require.Equal(t, "Team", event.Data.Name)
	require.Equal(t, []string{root.ID()}, event.Data.FileIDs)
	require.Equal(t, sharing.DriveRootTypeDirectory, event.Data.RootType)
	require.Equal(t, []map[string]any{
		{"member": inst.PageURL("", nil), "email": "alice@example.com", "read_only": false, "status": sharing.MemberStatusOwner},
		{"member": "", "read_only": false, "status": sharing.MemberStatusMailNotSent},
	}, event.Data.Members)
}

// A file shared alone is told as a drive whose root is a file, and a drive
// saved before its type was stored as a folder.
func TestDriveStateTellsTheTypeOfItsRoot(t *testing.T) {
	inst := pointerInstance(t)
	s := &sharing.Sharing{Owner: true, Active: true, Drive: true, Description: "Alone",
		DriveRootType: sharing.DriveRootTypeFile, Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{"alone"}}}}
	require.Equal(t, sharing.DriveRootTypeFile, stateOfDrive(inst, s, nil, time.Now()).RootType)
	s.DriveRootType = ""
	require.Equal(t, sharing.DriveRootTypeDirectory, stateOfDrive(inst, s, nil, time.Now()).RootType)
}

// The creation of a drive says, as its describe, whether an organization
// owns it.
func TestDriveCreatedTellsAnOrganizationDrive(t *testing.T) {
	inst := pointerInstance(t)
	withDriveEvents(t)
	_, root := ownedDrive(t, inst)
	member := sharing.Member{Status: sharing.MemberStatusMailNotSent, Email: "carol@example.com"}

	teamDrive(t, inst, root.ID(), member)
	slug, _ := inst.SlugAndDomain()
	inst.OrgID = slug
	require.NoError(t, instance.Update(inst))
	t.Cleanup(func() {
		inst.OrgID = ""
		_ = instance.Update(inst)
	})
	teamDrive(t, inst, root.ID(), member)

	events := lifecycleEvents(t, inst, "com.twake.drive.sharing.drive.created.v1")
	require.Len(t, events, 2)
	orgDrives := 0
	for _, e := range events {
		if e.Created.OrgDrive {
			orgDrives++
		}
	}
	require.Equal(t, 1, orgDrives, "the drive of the person says false, the one of the organization true")
}

// The additions to a drive that holds no pointer are told only when the
// drive events are on, and its losses with the drive events alone.
func TestDriveWithoutPointerIsToldOnlyWhenTheDriveEventsAreOn(t *testing.T) {
	inst := pointerInstance(t)
	withPointerSenders(t)
	s, _ := ownedDrive(t, inst)
	s.Members[3].Instance = "https://dave.example.net"
	s.Credentials = make([]sharing.Credentials, len(s.Members)-1)
	for i := range s.Credentials {
		s.Credentials[i].AccessToken = &auth.AccessToken{}
	}
	require.NoError(t, couchdb.UpdateDoc(inst, s))
	holds, err := driveHoldsPointers(inst, s)
	require.NoError(t, err)
	require.False(t, holds, "an addition is not told")

	config.GetConfig().PointerMemberEvents = false
	require.NoError(t, s.RevokeMember(inst, 1))
	require.Empty(t, memberEvents(t, inst))

	// What the sharing reads about the drive is kept per instance of Sharing.
	withDriveEvents(t)
	config.GetConfig().PointerMemberEvents = false
	holds, err = driveHoldsPointers(inst, s)
	require.NoError(t, err)
	require.True(t, holds, "an addition is told")
	s, err = sharing.FindSharing(inst, s.SID)
	require.NoError(t, err)
	require.NoError(t, s.RevokeMember(inst, 3))
	events := memberEvents(t, inst)
	require.Len(t, events, 1)
	require.Equal(t, "com.twake.drive.sharing.member.removed.v1", events[0].Type)
	require.Equal(t, s.SID, events[0].Member.SharingID)
}

func TestDescribeOfADriveWithoutPointer(t *testing.T) {
	inst := pointerInstance(t)
	s, _ := ownedDrive(t, inst)
	var published []messaging.PublishRequest
	pub := publisherFunc(func(req messaging.PublishRequest) error {
		published = append(published, req)
		return nil
	})
	describeAs := func(sender config.PointerSender) error {
		return describeDrive(context.Background(), pub, sender, []byte(`{"instance":"`+inst.Domain+`","sharing_id":"`+s.SID+`"}`))
	}

	require.ErrorIs(t, describeAs(testSenderConfig), rabbitmq.ErrMalformed)
	require.Empty(t, published)

	// Another sender is refused as well, until the drive events are on.
	other := config.PointerSender{User: "twake-grist", App: "grist-side-service", Mimes: []string{"application/vnd.twake.grist"}}
	require.ErrorIs(t, describeAs(other), rabbitmq.ErrMalformed)
	require.Empty(t, published)

	withDriveEvents(t)
	require.NoError(t, describeAs(testSenderConfig))
	require.NoError(t, describeAs(other))
	require.Len(t, published, 2)
	require.Equal(t, RoutingKeyDriveState, published[0].RoutingKey)
}

// The drive events do not need the member events.
func TestDriveEventsAloneTurnOnTheEventsOfEveryDrive(t *testing.T) {
	inst := pointerInstance(t)
	withDriveEvents(t)
	config.GetConfig().PointerMemberEvents = false
	_, root := ownedDrive(t, inst)

	s := teamDrive(t, inst, root.ID())
	require.Len(t, lifecycleEvents(t, inst, "com.twake.drive.sharing.drive.created.v1"), 1)
	holds, err := driveHoldsPointers(inst, s)
	require.NoError(t, err)
	require.True(t, holds)
}

// A creation retried after the drive was revoked or deleted is dropped.
func TestStaleDriveCreationIsDropped(t *testing.T) {
	inst := pointerInstance(t)
	withDriveEvents(t)
	_, root := ownedDrive(t, inst)
	s := teamDrive(t, inst, root.ID())
	created := lifecycleEvents(t, inst, "com.twake.drive.sharing.drive.created.v1")
	require.Len(t, created, 1)

	stale, err := staleDriveCreation(inst, &created[0])
	require.NoError(t, err)
	require.False(t, stale)

	require.NoError(t, s.Revoke(inst)) // deletes the drive
	stale, err = staleDriveCreation(inst, &created[0])
	require.NoError(t, err)
	require.True(t, stale)

	kept := teamDrive(t, inst, root.ID())
	kept.Reference = &sharing.Reference{Source: "org", ID: "ref"}
	require.NoError(t, couchdb.UpdateDoc(inst, kept))
	require.NoError(t, kept.Revoke(inst)) // kept, inactive
	stale, err = staleDriveCreation(inst, &eventMessage{Created: &driveState{SharingID: kept.SID}})
	require.NoError(t, err)
	require.True(t, stale)

	other := eventMessage{Member: &memberData{}}
	stale, err = staleDriveCreation(inst, &other)
	require.NoError(t, err)
	require.False(t, stale)
}

func TestDriveRemovedEvent(t *testing.T) {
	inst := pointerInstance(t)
	withPointerSenders(t)
	removed := func() []eventMessage {
		return lifecycleEvents(t, inst, "com.twake.drive.sharing.drive.removed.v1")
	}
	_, root := ownedDrive(t, inst)
	s := teamDrive(t, inst, root.ID())
	require.NoError(t, s.Revoke(inst))
	require.Empty(t, removed(), "the drive events are off")

	withDriveEvents(t)
	s = teamDrive(t, inst, root.ID())
	require.NoError(t, s.Revoke(inst))
	events := removed()
	require.Len(t, events, 1)

	pub := &fakePublisher{}
	sent, err := publishEvent(context.Background(), pub, inst, &events[0])
	require.NoError(t, err)
	require.True(t, sent)
	raw, err := json.Marshal(pub.requests[0].Payload)
	require.NoError(t, err)
	var event struct {
		Type string         `json:"type"`
		Time string         `json:"time"`
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(raw, &event))
	require.Equal(t, "com.twake.drive.sharing.drive.removed.v1", event.Type)
	require.Equal(t, event.Time, event.Data["at"])
	require.Equal(t, s.SID, event.Data["sharing_id"])
	require.Equal(t, inst.Domain, event.Data["instance"])
	require.Equal(t, "revoked", event.Data["reason"])
	require.Len(t, event.Data, 4)
}

// A drive revoked with its root in place is told revoked: its owner keeps the
// root. The trash of that root tells it trashed, once; only a root that comes
// back from the trash is told restored.
func TestDriveRemovedTellsWhy(t *testing.T) {
	inst := pointerInstance(t)
	withDriveEvents(t)
	fs := inst.VFS()
	const removedType, restoredType = "com.twake.drive.sharing.drive.removed.v1", "com.twake.drive.sharing.drive.restored.v1"
	reasons := func(sid string) []string {
		var all []string
		for _, e := range lifecycleEvents(t, inst, removedType) {
			if e.Removed.SharingID == sid {
				all = append(all, e.Removed.Reason)
			}
		}
		return all
	}
	restored := func(sid string) int {
		n := 0
		for _, e := range lifecycleEvents(t, inst, restoredType) {
			if e.Removed.SharingID == sid {
				n++
			}
		}
		return n
	}

	dir, err := vfs.Mkdir(fs, "/Unshared", nil)
	require.NoError(t, err)
	s := teamDrive(t, inst, dir.ID())
	require.NoError(t, s.Revoke(inst))
	require.Equal(t, []string{"revoked"}, reasons(s.SID))
	// Nothing to restore: the root never left.
	driveRestored(inst, dir.ID())
	require.Zero(t, restored(s.SID))

	dir, err = fs.DirByID(dir.ID())
	require.NoError(t, err)
	trashed, err := vfs.TrashDir(fs, dir)
	require.NoError(t, err)
	require.Equal(t, []string{"revoked", "trashed"}, reasons(s.SID))
	driveTrashed(inst, trashed.ID())
	require.Len(t, reasons(s.SID), 2)
	back, err := vfs.RestoreDir(fs, trashed)
	require.NoError(t, err)
	require.Equal(t, 1, restored(s.SID))
	_, err = vfs.TrashDir(fs, back)
	require.NoError(t, err)
	require.Equal(t, []string{"revoked", "trashed", "trashed"}, reasons(s.SID))

	// The trash of the root of an active drive tells it trashed, once.
	dir, err = vfs.Mkdir(fs, "/Trashed", nil)
	require.NoError(t, err)
	s = teamDrive(t, inst, dir.ID())
	dir, err = fs.DirByID(dir.ID())
	require.NoError(t, err)
	trashed, err = vfs.TrashDir(fs, dir)
	require.NoError(t, err)
	require.Equal(t, []string{"trashed"}, reasons(s.SID))
	// A revocation without the trash leaves the root trashed.
	driveRemoved(inst, s, time.Now())
	_, err = vfs.RestoreDir(fs, trashed)
	require.NoError(t, err)
	require.Equal(t, 1, restored(s.SID))

	// Revoked, shared again on the same root, then trashed: both drives are
	// told trashed before they are told restored.
	dir, err = vfs.Mkdir(fs, "/Shared again", nil)
	require.NoError(t, err)
	first := teamDrive(t, inst, dir.ID())
	require.NoError(t, first.Revoke(inst))
	second := teamDrive(t, inst, dir.ID())
	dir, err = fs.DirByID(dir.ID())
	require.NoError(t, err)
	trashed, err = vfs.TrashDir(fs, dir)
	require.NoError(t, err)
	require.Equal(t, []string{"revoked", "trashed"}, reasons(first.SID))
	require.Equal(t, []string{"trashed"}, reasons(second.SID))
	_, err = vfs.RestoreDir(fs, trashed)
	require.NoError(t, err)
	require.Equal(t, 1, restored(first.SID))
	require.Equal(t, 1, restored(second.SID))
}

func TestDriveRenamedEvent(t *testing.T) {
	inst := pointerInstance(t)
	withPointerSenders(t)
	renamed := func() []eventMessage {
		return lifecycleEvents(t, inst, "com.twake.drive.sharing.drive.renamed.v1")
	}
	_, root := ownedDrive(t, inst)
	s := teamDrive(t, inst, root.ID())
	require.NoError(t, s.PatchDescription(inst, "Off"))
	require.Empty(t, renamed(), "the drive events are off")

	withDriveEvents(t)
	require.NoError(t, s.PatchDescription(inst, "Projects"))
	require.NoError(t, s.PatchDescription(inst, "Projects"))
	events := renamed()
	require.Len(t, events, 1, "once per change")
	require.Equal(t, s.SID, events[0].Renamed.SharingID)
	require.Equal(t, inst.Domain, events[0].Renamed.Instance)
	require.Equal(t, "Projects", events[0].Renamed.Name)
	require.NoError(t, s.PatchDescription(inst, " "))
	require.NoError(t, s.PatchDescription(inst, "Projects"))
	events = renamed()
	require.Len(t, events, 2, "a blank name is not told")

	pub := &fakePublisher{}
	sent, err := publishEvent(context.Background(), pub, inst, &events[0])
	require.NoError(t, err)
	require.True(t, sent)
	raw, err := json.Marshal(pub.requests[0].Payload)
	require.NoError(t, err)
	var event struct {
		Type string         `json:"type"`
		Time string         `json:"time"`
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(raw, &event))
	require.Equal(t, "com.twake.drive.sharing.drive.renamed.v1", event.Type)
	require.Equal(t, event.Time, event.Data["at"])
	require.Equal(t, "Projects", event.Data["name"])
	require.Len(t, event.Data, 4)

	// A recipient, or a drive no longer active, tells nothing.
	s.Owner = false
	require.NoError(t, s.PatchDescription(inst, "Recipient"))
	s.Owner, s.Active = true, false
	require.NoError(t, s.PatchDescription(inst, "Inactive"))
	require.Len(t, renamed(), 2)
}

// A drive that is kept after its revocation (it has a reference, as an
// organization drive) is told removed once, when it stops being active.
func TestKeptDriveRevokedIsToldRemovedOnce(t *testing.T) {
	inst := pointerInstance(t)
	withDriveEvents(t)
	_, root := ownedDrive(t, inst)
	s := teamDrive(t, inst, root.ID())
	s.Reference = &sharing.Reference{Source: "org", ID: "ref"}
	require.NoError(t, couchdb.UpdateDoc(inst, s))
	removed := func() int {
		return len(lifecycleEvents(t, inst, "com.twake.drive.sharing.drive.removed.v1"))
	}

	require.NoError(t, s.Revoke(inst))
	require.Equal(t, 1, removed())
	kept, err := sharing.FindSharing(inst, s.SID)
	require.NoError(t, err)
	require.False(t, kept.Active)

	// The removal job of an organization drive revokes it again.
	require.NoError(t, kept.Revoke(inst))
	require.Equal(t, 1, removed())
}

// The last member who leaves by herself closes the drive: told removed once.
func TestDriveLeftByItsLastMemberIsToldRemovedOnce(t *testing.T) {
	inst := pointerInstance(t)
	withDriveEvents(t)
	_, root := ownedDrive(t, inst)
	s := teamDrive(t, inst, root.ID(), sharing.Member{Status: sharing.MemberStatusReady, Instance: "https://bob.example.net", Email: "bob@example.com"})
	s.Credentials[0].AccessToken = &auth.AccessToken{}
	require.NoError(t, couchdb.UpdateDoc(inst, s))

	require.NoError(t, s.RevokeRecipientByNotification(inst, &s.Members[1]))
	require.Len(t, lifecycleEvents(t, inst, "com.twake.drive.sharing.drive.removed.v1"), 1)
	require.Len(t, memberEvents(t, inst), 1)
	_, err := sharing.FindSharing(inst, s.SID)
	require.True(t, couchdb.IsNotFoundError(err), "the drive is deleted")
}

func TestDriveDestroyedEvent(t *testing.T) {
	inst := pointerInstance(t)
	withDriveEvents(t)
	fs := inst.VFS()
	const removedType, destroyedType = "com.twake.drive.sharing.drive.removed.v1", "com.twake.drive.sharing.drive.destroyed.v1"
	told := func(typ, sid string) int {
		n := 0
		for _, e := range lifecycleEvents(t, inst, typ) {
			if e.Removed.SharingID == sid {
				n++
			}
		}
		return n
	}
	push := func(vfs.TrashJournal) error { return nil }
	drive := func(name string) (*vfs.DirDoc, *sharing.Sharing) {
		dir, err := vfs.Mkdir(fs, "/"+name, nil)
		require.NoError(t, err)
		s := teamDrive(t, inst, dir.ID())
		// The sharing wrote its reference on the folder.
		dir, err = fs.DirByID(dir.ID())
		require.NoError(t, err)
		return dir, s
	}

	// Trashed, then purged alone: the owner or the retention of the trash.
	dir, s := drive("Purged")
	trashed, err := vfs.TrashDir(fs, dir)
	require.NoError(t, err)
	require.Equal(t, 1, told(removedType, s.SID))
	require.Zero(t, told(destroyedType, s.SID))
	// Read again, as a purge does.
	trashed, err = fs.DirByID(trashed.ID())
	require.NoError(t, err)
	require.NoError(t, fs.DestroyDirAndContent(trashed, push))
	require.Equal(t, 1, told(destroyedType, s.SID))

	// Purged with the whole trash.
	dir, s = drive("Emptied")
	_, err = vfs.TrashDir(fs, dir)
	require.NoError(t, err)
	trash, err := fs.DirByID(consts.TrashDirID)
	require.NoError(t, err)
	require.NoError(t, fs.DestroyDirContent(trash, push))
	require.Equal(t, 1, told(destroyedType, s.SID))

	// Destroyed without going through the trash.
	dir, s = drive("Destroyed")
	require.NoError(t, fs.DestroyDirAndContent(dir, push))
	require.Equal(t, 1, told(removedType, s.SID))
	require.Equal(t, 1, told(destroyedType, s.SID))

	// Revoked with its folder left in place (as an organization drive, which
	// keeps its sharing): told destroyed when the folder is.
	dir, s = drive("Revoked")
	s.Reference = &sharing.Reference{Source: "org", ID: "ref"}
	require.NoError(t, couchdb.UpdateDoc(inst, s))
	require.NoError(t, s.Revoke(inst))
	require.Zero(t, told(destroyedType, s.SID))
	dir, err = fs.DirByID(dir.ID())
	require.NoError(t, err)
	require.NoError(t, fs.DestroyDirAndContent(dir, push))
	require.Equal(t, 1, told(destroyedType, s.SID))

	// A drive on a single file.
	file, err := vfs.NewFileDoc("Plan.txt", consts.RootDirID, -1, nil, "text/plain", "text", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	w, err := fs.CreateFile(file, nil)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	s = teamDrive(t, inst, file.ID())
	file, err = fs.FileByID(file.ID())
	require.NoError(t, err)
	require.NoError(t, fs.DestroyFile(file))
	require.Equal(t, 1, told(destroyedType, s.SID))
	var kept couchdb.JSONDoc
	require.True(t, couchdb.IsNotFoundError(couchdb.GetDoc(inst, consts.PointerSyncs, removedRootID(file.ID()), &kept)), "the root is dropped once told")

	// Only the drives kept by the stack itself are told: neither a map in the
	// files database nor a kept root naming an active drive.
	dir, s = drive("Active")
	other, _ := drive("Other")
	require.NoError(t, couchdb.PutLocal(inst, consts.Files, "removed-drive-roots", map[string]interface{}{dir.ID(): []interface{}{s.SID}}))
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, &couchdb.JSONDoc{Type: consts.PointerSyncs, M: map[string]interface{}{
		"_id": removedRootID(other.ID()), "sids": []interface{}{s.SID},
	}}))
	require.NoError(t, fs.DestroyDirAndContent(other, push))
	require.Zero(t, told(destroyedType, s.SID))

	// Nothing with the switch off, when removed or destroyed.
	total := len(lifecycleEvents(t, inst, destroyedType))
	dir, _ = drive("Off")
	config.GetConfig().PointerDriveEvents = false
	require.NoError(t, fs.DestroyDirAndContent(dir, push))
	require.Len(t, lifecycleEvents(t, inst, destroyedType), total)
}

func TestDriveRestoredEvent(t *testing.T) {
	inst := pointerInstance(t)
	withDriveEvents(t)
	fs := inst.VFS()
	const restoredType, destroyedType = "com.twake.drive.sharing.drive.restored.v1", "com.twake.drive.sharing.drive.destroyed.v1"
	const removedType = "com.twake.drive.sharing.drive.removed.v1"
	told := func(typ, sid string) int {
		n := 0
		for _, e := range lifecycleEvents(t, inst, typ) {
			if e.Removed.SharingID == sid {
				n++
			}
		}
		return n
	}
	push := func(vfs.TrashJournal) error { return nil }

	// Trashed then restored: told once, the drive stays revoked, and a later
	// destruction is still told.
	dir, err := vfs.Mkdir(fs, "/Restored", nil)
	require.NoError(t, err)
	s := teamDrive(t, inst, dir.ID())
	dir, err = fs.DirByID(dir.ID())
	require.NoError(t, err)
	trashed, err := vfs.TrashDir(fs, dir)
	require.NoError(t, err)
	restored, err := vfs.RestoreDir(fs, trashed)
	require.NoError(t, err)
	require.Equal(t, 1, told(restoredType, s.SID))
	event := lifecycleEvents(t, inst, restoredType)[0]
	require.Equal(t, inst.Domain, event.Removed.Instance)
	// A second restoration with no removal between tells nothing
	driveRestored(inst, restored.ID())
	require.Equal(t, 1, told(restoredType, s.SID))

	// The restored root goes back to the trash: removed again, then restored
	// again, each once.
	require.Equal(t, 1, told(removedType, s.SID))
	trashed, err = vfs.TrashDir(fs, restored)
	require.NoError(t, err)
	require.Equal(t, 2, told(removedType, s.SID))
	restored, err = vfs.RestoreDir(fs, trashed)
	require.NoError(t, err)
	require.Equal(t, 2, told(restoredType, s.SID))
	require.NoError(t, fs.DestroyDirAndContent(restored, push))
	require.Equal(t, 1, told(destroyedType, s.SID))

	// A drive on a single file: its root tells its restoration too.
	file, err := vfs.NewFileDoc("Single.txt", consts.RootDirID, -1, nil, "text/plain", "text", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	w, err := fs.CreateFile(file, nil)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	single := teamDrive(t, inst, file.ID())
	file, err = fs.FileByID(file.ID())
	require.NoError(t, err)
	trashedFile, err := vfs.TrashFile(fs, file)
	require.NoError(t, err)
	require.Equal(t, 1, told(removedType, single.SID))
	restoredFile, err := vfs.RestoreFile(fs, trashedFile)
	require.NoError(t, err)
	require.Equal(t, 1, told(restoredType, single.SID))
	require.NoError(t, fs.DestroyFile(restoredFile))
	require.Equal(t, 1, told(destroyedType, single.SID))

	// A plain folder, or a kept root naming an active drive: nothing.
	plain, err := vfs.Mkdir(fs, "/Plain", nil)
	require.NoError(t, err)
	active, err := vfs.Mkdir(fs, "/Active", nil)
	require.NoError(t, err)
	live := teamDrive(t, inst, active.ID())
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, &couchdb.JSONDoc{Type: consts.PointerSyncs, M: map[string]interface{}{
		"_id": removedRootID(plain.ID()), "sids": []interface{}{live.SID},
	}}))
	plain, err = vfs.TrashDir(fs, plain)
	require.NoError(t, err)
	_, err = vfs.RestoreDir(fs, plain)
	require.NoError(t, err)
	require.Zero(t, told(restoredType, live.SID))
}
