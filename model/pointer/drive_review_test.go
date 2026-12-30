package pointer

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/messaging"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/require"
)

// R3: a drive restore older than the trash of the folder of the pointer
// leaves it in the trash.
func TestDriveRestoreOlderThanTheTrashOfItsFolder(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	_, root := ownedDrive(t, inst)
	sub, err := vfs.Mkdir(fs, "/Team/Sub", nil)
	require.NoError(t, err)
	file := namedPointer(t, inst, sub.ID(), "plan-0001", "doc")
	trashed := time.Now().UTC()
	sub, err = fs.DirByID(sub.ID())
	require.NoError(t, err)
	sub.CozyMetadata = vfs.NewCozyMetadata(inst.PageURL("/", nil))
	sub.CozyMetadata.TrashedAt = &trashed
	_, err = vfs.TrashDir(fs, sub)
	require.NoError(t, err)

	older := trashed.Add(-time.Second)
	require.NoError(t, deliver(batchOf(commandOf(inst, OpRestore, "doc", older, `,"scope":"drive"`))))
	stored, err := fs.FileByID(file.ID())
	require.NoError(t, err)
	require.True(t, stored.Trashed, "a restore read before the trash of the folder changes nothing")
	_ = root
}

// R4: a personal folder replaced at its path by a drive that existed before
// the trash does not make the trashed pointer a drive one.
func TestDriveMovedOnThePathOfATrashedPersonalPointer(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	old, err := vfs.Mkdir(fs, "/Old", nil)
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true, CreatedAt: time.Now().Add(-time.Hour),
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{old.ID()}}}}))
	proj, err := vfs.Mkdir(fs, "/Proj", nil)
	require.NoError(t, err)
	file := pointerFile(t, inst, proj.ID(), "Plan.docs-note", "doc")
	// Real dates: the folder and the drive are older than the trash, which is
	// now, and the drive is renamed on the freed path after it.
	_, err = vfs.TrashFile(fs, file)
	require.NoError(t, err)
	require.NoError(t, fs.DestroyDirAndContent(proj, fs.EnsureErased))
	name := "Proj"
	_, err = vfs.ModifyDirMetadata(fs, old, &vfs.DocPatch{Name: &name})
	require.NoError(t, err)

	later := time.Now().Add(time.Second).UTC()
	require.NoError(t, deliver(batchOf(commandOf(inst, OpRestore, "doc", later, `,"scope":"drive"`))))
	require.NoError(t, deliver(batchOf(commandOf(inst, OpRemove, "doc", later.Add(time.Second), `,"scope":"drive"`))))
	stored, err := fs.FileByID(file.ID())
	require.NoError(t, err, "the drive did not hold the pointer when it went to the trash")
	require.True(t, stored.Trashed, "nor does a drive restore put it in the drive")
}

// A file trashed before the stack wrote the trace of its place is in no known
// place: no command touches it, and no second pointer is made next to it.
func TestAPointerTrashedWithoutATraceIsInNoKnownPlace(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	_, root := ownedDrive(t, inst)
	file := pointerFile(t, inst, root.ID(), "Plan.docs-note", "doc")
	trashed, err := vfs.TrashFile(fs, file)
	require.NoError(t, err)
	trashed.TrashedFrom = ""
	require.NoError(t, couchdb.UpdateDoc(inst, trashed))

	later := time.Now().Add(time.Second).UTC()
	require.NoError(t, deliver(batchOf(commandOf(inst, OpRemove, "doc", later, `,"scope":"drive"`))))
	require.NoError(t, deliver(batchOf(commandOf(inst, OpRemove, "doc", later.Add(time.Second), ""))))
	_, err = fs.FileByID(file.ID())
	require.NoError(t, err, "neither the drive nor the personal remove takes it")
}

// R5: describe follows the placement of the commands: a pointer trashed
// before its folder became a drive does not make the drive hold it.
func TestDescribeIgnoresAPointerTrashedBeforeTheDrive(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	proj, err := vfs.Mkdir(fs, "/Proj", nil)
	require.NoError(t, err)
	file := pointerFile(t, inst, proj.ID(), "Plan.docs-note", "doc")
	trashed := time.Now().Add(-time.Minute).UTC()
	file.CozyMetadata.TrashedAt = &trashed
	_, err = vfs.TrashFile(fs, file)
	require.NoError(t, err)
	s := &sharing.Sharing{Owner: true, Active: true, Drive: true, CreatedAt: time.Now(),
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{proj.ID()}}}}
	require.NoError(t, couchdb.CreateDoc(inst, s))

	var published []messaging.PublishRequest
	h := commandHandler{senders: testHandler.senders, publisher: publisherFunc(func(req messaging.PublishRequest) error {
		published = append(published, req)
		return nil
	})}
	err = h.Handle(context.Background(), amqp.Delivery{RoutingKey: RoutingKeyDescribe, UserId: testSender,
		Body: fmt.Appendf(nil, `{"instance":%q,"sharing_id":%q}`, inst.Domain, s.SID)})
	require.ErrorIs(t, err, rabbitmq.ErrMalformed)
	require.Empty(t, published)
}

// R6: the scope is read again for each command: a folder moved out of the
// drive between two items of a batch takes its pointer out of the drive.
func TestDriveScopeIsReadAgainForEachItem(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	ownedDrive(t, inst)
	sub, err := vfs.Mkdir(fs, "/Team/Sub", nil)
	require.NoError(t, err)
	file := pointerFile(t, inst, sub.ID(), "Plan.docs-note", "doc")
	b, err := ParseBatch(batchOf(
		commandOf(inst, OpEnsure, "doc", time.Now().Add(time.Second).UTC(), `,"scope":"drive","name":"Budget.docs-note","onlyIfExists":true`),
		commandOf(inst, OpTrash, "doc", time.Now().Add(2*time.Second).UTC(), `,"scope":"drive"`),
	))
	require.NoError(t, err)
	for i := range b.Items {
		require.NoError(t, b.Items[i].check(b))
	}
	run := &batchRun{apps: map[string]string{}}
	require.NoError(t, run.applyCommand(b, &b.Items[0]))
	root := consts.RootDirID
	_, err = vfs.ModifyDirMetadata(fs, sub, &vfs.DocPatch{DirID: &root})
	require.NoError(t, err)
	require.NoError(t, run.applyCommand(b, &b.Items[1]))
	stored, err := fs.FileByID(file.ID())
	require.NoError(t, err)
	require.False(t, stored.Trashed, "out of the drive, the drive trash does not reach it")
}

// R7: an illegal domain is a malformed describe, not a failure to retry.
func TestDescribeOfAnIllegalDomain(t *testing.T) {
	pointerInstance(t)
	err := testHandler.Handle(context.Background(), amqp.Delivery{RoutingKey: RoutingKeyDescribe, UserId: testSender,
		Body: []byte(`{"instance":"not a domain/..","sharing_id":"drive"}`)})
	require.ErrorIs(t, err, rabbitmq.ErrMalformed)
}

// R8: a drive command checks the size of the document ID too.
func TestDriveCommandWithAnOversizedDocumentID(t *testing.T) {
	inst := pointerInstance(t)
	long := strings.Repeat("d", maxExternalID+1)
	err := deliver(batchOf(commandOf(inst, OpTrash, long, time.Now().UTC(), `,"scope":"drive"`)))
	require.ErrorIs(t, err, rabbitmq.ErrMalformed)
}
