package pointer

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/messaging"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/require"
)

type publisherFunc func(messaging.PublishRequest) error

func (f publisherFunc) Publish(_ context.Context, req messaging.PublishRequest) error { return f(req) }

// ownedDrive is a shared drive the instance owns, with Bob as a reader.
func ownedDrive(t *testing.T, inst *instance.Instance) (*sharing.Sharing, *vfs.DirDoc) {
	t.Helper()
	root, err := vfs.Mkdir(inst.VFS(), "/Team", nil)
	require.NoError(t, err)
	s := &sharing.Sharing{Owner: true, Active: true, Drive: true, Description: "Team",
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{root.ID()}}},
		Members: []sharing.Member{
			{Status: sharing.MemberStatusOwner, Instance: inst.PageURL("", nil), Email: "alice@example.com"},
			{Status: sharing.MemberStatusReady, Instance: "https://bob.example.net", Email: "bob@example.com", ReadOnly: true},
			{Status: sharing.MemberStatusMailNotSent, Email: "carol@example.com"},
			{Status: sharing.MemberStatusReady, Email: "dave@example.com"},
		}}
	require.NoError(t, couchdb.CreateDoc(inst, s))
	return s, root
}

func TestDriveCommands(t *testing.T) {
	inst := pointerInstance(t)
	_, root := ownedDrive(t, inst)
	// After the drive pointer is made by a person, and within the skew allowed.
	t0 := time.Now().Add(time.Second).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", t0))))
	personal := livePointer(t, inst, "doc")
	inDrive := pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc")
	driveOnly := func(t *testing.T) *vfs.FileDoc {
		t.Helper()
		r, err := NewScopeResolver(inst)
		require.NoError(t, err)
		files, err := r.FindTrustedByExternalID(docsMime, "doc", ScopeDrive)
		require.NoError(t, err)
		require.Len(t, files, 1)
		return files[0]
	}
	drive := func(op Operation, asOf time.Time, fields string) error {
		return deliver(batchOf(commandOf(inst, op, "doc", asOf, `,"scope":"drive"`+fields)))
	}

	require.NoError(t, drive(OpEnsure, t0.Add(time.Minute), `,"name":"Budget.docs-note","onlyIfExists":true`))
	require.Equal(t, inDrive.ID(), driveOnly(t).ID())
	require.Equal(t, "Budget.docs-note", driveOnly(t).DocName)
	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	mine, err := r.FindTrustedByExternalID(docsMime, "doc", ScopePersonal)
	require.NoError(t, err)
	require.Len(t, mine, 1)
	require.Equal(t, personal.Rev(), mine[0].Rev(), "the personal pointer is not the drive's")

	require.NoError(t, drive(OpTrash, t0.Add(2*time.Minute), ""))
	trashed, err := r.FindTrustedByExternalID(docsMime, "doc", ScopeDrive)
	require.NoError(t, err)
	require.Empty(t, trashed)
	require.NoError(t, drive(OpRestore, t0.Add(3*time.Minute), ""))
	require.Equal(t, root.ID(), driveOnly(t).DirID)

	// Older than the restore: nothing.
	require.NoError(t, drive(OpRemove, t0.Add(150*time.Second), ""))
	driveOnly(t)
	require.NoError(t, drive(OpRemove, t0.Add(4*time.Minute), ""))
	gone, err := r.FindTrustedByExternalID(docsMime, "doc", ScopeDrive)
	require.NoError(t, err)
	require.Empty(t, gone)
	livePointer(t, inst, "doc")
}

func TestDriveEnsureNeverCreates(t *testing.T) {
	err := handleBatch(batchOf(`{"op":"ensure","instance":"one.test","externalId":"doc","name":"A.docs-note","scope":"drive","asOf":"2026-01-01T00:00:00Z"}`),
		testSenderConfig, sameDomain, 1, func(*Batch, *BatchItem) error {
			t.Error("applied a drive ensure without onlyIfExists")
			return nil
		})
	require.ErrorIs(t, err, rabbitmq.ErrMalformed)
}

func TestDescribeDrive(t *testing.T) {
	inst := pointerInstance(t)
	s, root := ownedDrive(t, inst)
	var published []messaging.PublishRequest
	h := commandHandler{senders: testHandler.senders, publisher: publisherFunc(func(req messaging.PublishRequest) error {
		published = append(published, req)
		return nil
	})}
	describeAs := func(user, instance, sharingID string) error {
		return h.Handle(context.Background(), amqp.Delivery{RoutingKey: RoutingKeyDescribe, UserId: user,
			Body: fmt.Appendf(nil, `{"instance":%q,"sharing_id":%q}`, instance, sharingID)})
	}
	describe := func(instance, sharingID string) error { return describeAs(testSender, instance, sharingID) }

	// A drive without any pointer of the sender's types says nothing.
	require.ErrorIs(t, describe(inst.Domain, s.SID), rabbitmq.ErrMalformed)
	require.Empty(t, published)
	pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc")

	before := time.Now().UTC()
	require.NoError(t, describe(inst.Domain, s.SID))
	require.Len(t, published, 1)
	require.Equal(t, rabbitmq.ExchangeActivity, published[0].Exchange)
	require.Equal(t, RoutingKeyDriveState, published[0].RoutingKey)
	event := published[0].Payload.(rabbitmq.CloudEvent)
	state := event.Data.(driveState)
	require.Equal(t, s.SID, state.SharingID)
	require.Equal(t, []string{root.ID()}, state.FileIDs)
	require.False(t, state.At.Before(before))
	require.Equal(t, []driveMember{
		{Member: inst.PageURL("", nil), Email: "alice@example.com", Status: sharing.MemberStatusOwner},
		{Member: "https://bob.example.net", Email: "bob@example.com", ReadOnly: true, Status: sharing.MemberStatusReady},
		// Invited: no e-mail, as the drive is not theirs yet.
		{Status: sharing.MemberStatusMailNotSent},
	}, state.Members)
	require.False(t, state.OrgDrive)

	// The drive of an organization says so, and has no owner among its members.
	slug, _ := inst.SlugAndDomain()
	inst.OrgID = slug
	require.NoError(t, instance.Update(inst))
	require.NoError(t, describe(inst.Domain, s.SID))
	require.Len(t, published, 2)
	orgState := published[1].Payload.(rabbitmq.CloudEvent).Data.(driveState)
	require.True(t, orgState.OrgDrive)
	require.Len(t, orgState.Members, 2)
	for _, m := range orgState.Members {
		require.NotEqual(t, sharing.MemberStatusOwner, m.Status)
	}
	inst.OrgID = ""
	require.NoError(t, instance.Update(inst))
	published = published[:1]

	grist := commandHandler{senders: map[string]config.PointerSender{"twake-grist": {App: "grist-side-service", Mimes: []string{"application/vnd.twake.grist"}}},
		publisher: h.publisher}
	err := grist.Handle(context.Background(), amqp.Delivery{RoutingKey: RoutingKeyDescribe, UserId: "twake-grist",
		Body: fmt.Appendf(nil, `{"instance":%q,"sharing_id":%q}`, inst.Domain, s.SID)})
	require.ErrorIs(t, err, rabbitmq.ErrMalformed, "a drive without Grist pointers is not Grist's to read")

	// Not a drive the instance owns, or no such sharing: nothing is published.
	other := &sharing.Sharing{Owner: false, Active: true, Drive: true}
	require.NoError(t, couchdb.CreateDoc(inst, other))
	require.ErrorIs(t, describe(inst.Domain, other.SID), rabbitmq.ErrMalformed)
	require.ErrorIs(t, describe(inst.Domain, "missing"), rabbitmq.ErrMalformed)
	require.ErrorIs(t, describe("unknown.cozy.local", s.SID), rabbitmq.ErrMalformed)
	require.ErrorIs(t, describeAs("someone", inst.Domain, s.SID), rabbitmq.ErrMalformed, "only a sender may ask")
	require.Len(t, published, 1)

	t.Run("OnlyCompleteMembershipIsPublished", func(t *testing.T) {
		conf := config.GetConfig()
		original := conf.Contexts
		t.Cleanup(func() { conf.Contexts = original })
		settings := map[string]interface{}{}
		conf.Contexts = map[string]interface{}{config.DefaultInstanceContext: settings}

		for _, limit := range []float64{0, 2} {
			settings["max_members_per_sharing"] = limit
			err := describe(inst.Domain, s.SID)
			require.ErrorIs(t, err, rabbitmq.ErrMalformed)
			require.ErrorContains(t, err, "member limit")
			require.Len(t, published, 1, "no partial state on the activity exchange")
		}

		// The fourth entry is ready without an instance and is skipped.
		settings["max_members_per_sharing"] = 3.0
		require.NoError(t, describe(inst.Domain, s.SID))
		require.Len(t, published, 2)
		replayed := published[1].Payload.(rabbitmq.CloudEvent).Data.(driveState)
		require.Equal(t, state.Members, replayed.Members)
	})
}

func TestDriveStateMembers(t *testing.T) {
	org := &instance.Instance{Domain: "team.example", OrgID: "team"}
	members := []sharing.Member{
		{Status: sharing.MemberStatusOwner, Instance: "https://team.example"},
		{Status: sharing.MemberStatusReady, Instance: "https://alice.example"},
		{Status: sharing.MemberStatusReady, Email: "missing-instance@example.com"},
		{Status: sharing.MemberStatusReady, Instance: "https://bob.example"},
	}
	empty, truncated := driveStateMembers(org, members[:1], 1)
	require.False(t, truncated)
	require.Equal(t, []driveMember{}, empty)

	exact, truncated := driveStateMembers(org, members[:3], 1)
	require.False(t, truncated)
	require.Equal(t, []driveMember{{Member: "https://alice.example", Status: sharing.MemberStatusReady}}, exact)

	partial, truncated := driveStateMembers(org, members, 1)
	require.True(t, truncated)
	require.Equal(t, exact, partial)
}

func TestDriveCommandsOnTheTrashAndAFileRoot(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	_, root := ownedDrive(t, inst)
	t0 := time.Now().Add(time.Second).UTC()
	trashed, err := vfs.TrashFile(fs, pointerFile(t, inst, root.ID(), "Old.docs-note", "doc"))
	require.NoError(t, err)
	fileRoot := pointerFile(t, inst, consts.RootDirID, "Shared.docs-note", "doc")
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true, DriveRootType: sharing.DriveRootTypeFile,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{fileRoot.ID()}}}}))
	drive := func(op Operation, asOf time.Time, fields string) error {
		return deliver(batchOf(commandOf(inst, op, "doc", asOf, `,"scope":"drive"`+fields)))
	}

	require.NoError(t, drive(OpEnsure, t0, `,"name":"Budget.docs-note","onlyIfExists":true`))
	renamed, err := fs.FileByID(fileRoot.ID())
	require.NoError(t, err)
	require.Equal(t, "Budget.docs-note", renamed.DocName, "the root of a single-file drive is the drive's")
	stillTrashed, err := fs.FileByID(trashed.ID())
	require.NoError(t, err)
	require.True(t, stillTrashed.Trashed)

	require.NoError(t, drive(OpRemove, t0.Add(time.Minute), ""))
	_, err = fs.FileByID(trashed.ID())
	require.Error(t, err, "the trash of the drive goes too")
	_, err = fs.FileByID(fileRoot.ID())
	require.Error(t, err)
}

func TestDriveRestoreLeavesAPersonalPointer(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	t0 := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", t0))))
	projects, err := vfs.Mkdir(fs, "/Projects", nil)
	require.NoError(t, err)
	pointer := livePointer(t, inst, "doc")
	moved, err := vfs.ModifyFileMetadata(fs, pointer, &vfs.DocPatch{DirID: &projects.DocID})
	require.NoError(t, err)
	moved.CozyMetadata.UpdatedAt = time.Now()
	_, err = vfs.TrashFile(fs, moved)
	require.NoError(t, err)
	// The folder becomes a drive after the pointer went to the trash.
	s := &sharing.Sharing{Owner: true, Active: true, Drive: true, CreatedAt: time.Now().Add(time.Second),
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{projects.ID()}}}}
	require.NoError(t, couchdb.CreateDoc(inst, s))

	require.NoError(t, deliver(batchOf(commandOf(inst, OpRestore, "doc", time.Now().UTC(), `,"scope":"drive"`))))
	still, err := fs.FileByID(pointer.ID())
	require.NoError(t, err)
	require.True(t, still.Trashed, "a personal pointer is not restored into a drive")
}

func TestDriveRestoreOfAPointerOlderThanItsDrive(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	team, err := vfs.Mkdir(fs, "/Equipe", nil)
	require.NoError(t, err)
	pointer := pointerFile(t, inst, team.ID(), "Plan.docs-note", "doc")
	// The folder becomes a drive after the pointer is in it.
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true, CreatedAt: time.Now().Add(time.Second),
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{team.ID()}}}}))
	t0 := time.Now().Add(2 * time.Second).UTC()
	drive := func(op Operation, asOf time.Time) error {
		return deliver(batchOf(commandOf(inst, op, "doc", asOf, `,"scope":"drive"`)))
	}
	require.NoError(t, drive(OpTrash, t0))
	trashed, err := fs.FileByID(pointer.ID())
	require.NoError(t, err)
	require.True(t, trashed.Trashed)
	require.NoError(t, drive(OpRestore, t0.Add(time.Second)))
	restored, err := fs.FileByID(pointer.ID())
	require.NoError(t, err)
	require.False(t, restored.Trashed, "trashed by the drive, it comes back to the drive")
	require.Equal(t, team.ID(), restored.DirID)
}

func TestPersonalRemoveOfAPointerTrashedBeforeItsDrive(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	t0 := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", t0))))
	projects, err := vfs.Mkdir(fs, "/Projects", nil)
	require.NoError(t, err)
	pointer := livePointer(t, inst, "doc")
	moved, err := vfs.ModifyFileMetadata(fs, pointer, &vfs.DocPatch{DirID: &projects.DocID})
	require.NoError(t, err)
	moved.CozyMetadata.UpdatedAt = time.Now()
	_, err = vfs.TrashFile(fs, moved)
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true, CreatedAt: time.Now().Add(time.Second),
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{projects.ID()}}}}))

	// A drive remove leaves it, a personal one takes it.
	require.NoError(t, deliver(batchOf(commandOf(inst, OpRemove, "doc", time.Now().UTC(), `,"scope":"drive"`))))
	_, err = fs.FileByID(pointer.ID())
	require.NoError(t, err)
	require.NoError(t, deliver(batchOf(commandOf(inst, OpRemove, "doc", time.Now().UTC(), ""))))
	_, err = fs.FileByID(pointer.ID())
	require.Error(t, err)
}

func TestPersonalRestoreOfAPointerTrashedBeforeItsDrive(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	t0 := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", t0))))
	projects, err := vfs.Mkdir(fs, "/Projects", nil)
	require.NoError(t, err)
	pointer := livePointer(t, inst, "doc")
	moved, err := vfs.ModifyFileMetadata(fs, pointer, &vfs.DocPatch{DirID: &projects.DocID})
	require.NoError(t, err)
	moved.CozyMetadata.UpdatedAt = time.Now()
	_, err = vfs.TrashFile(fs, moved)
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true, CreatedAt: time.Now().Add(time.Second),
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{projects.ID()}}}}))

	// The ensure of a reconcile takes it out of the trash, but not into the
	// drive its folder became: its members would see the title.
	require.NoError(t, deliver(batchOf(commandOf(inst, OpEnsure, "doc", time.Now().UTC(), `,"name":"Plan.docs-note","role":"editor","trashed":false`))))
	restored, err := fs.FileByID(pointer.ID())
	require.NoError(t, err)
	require.False(t, restored.Trashed)
	path, err := restored.Path(fs)
	require.NoError(t, err)
	require.Equal(t, "/Docs/Plan.docs-note", path)
}

func TestPersonalRemoveLeavesAPointerTrashedWithItsDriveFolder(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	sub, err := vfs.MkdirAll(fs, "/Equipe/Sub")
	require.NoError(t, err)
	pointer := pointerFile(t, inst, sub.ID(), "Plan.docs-note", "doc")
	team, err := fs.DirByPath("/Equipe")
	require.NoError(t, err)
	// The pointer is there before the folder becomes a drive, the subfolder is trashed after.
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true, CreatedAt: time.Now().Add(time.Second),
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{team.ID()}}}}))
	sub, err = fs.DirByID(sub.ID())
	require.NoError(t, err)
	at := time.Now().Add(2 * time.Second)
	sub.CozyMetadata = vfs.NewCozyMetadata(inst.PageURL("/", nil))
	sub.CozyMetadata.TrashedAt = &at
	_, err = vfs.TrashDir(fs, sub)
	require.NoError(t, err)

	require.NoError(t, deliver(batchOf(commandOf(inst, OpRemove, "doc", time.Now().UTC(), ""))))
	_, err = fs.FileByID(pointer.ID())
	require.NoError(t, err, "trashed with a folder of the drive, it is the drive's")
	require.NoError(t, deliver(batchOf(syncOf(inst, time.Now().UTC(), Wanted{DocExternalID: "other", Name: "Other.docs-note", Role: "editor"}))))
	_, err = fs.FileByID(pointer.ID())
	require.NoError(t, err, "nor does the sync take it")
}
