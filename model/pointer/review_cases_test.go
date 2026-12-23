package pointer

import (
	"io"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/stretchr/testify/require"
)

// A creation interrupted after the Files document and before the storage
// (Afero writes the document, then moves the content) is completed by the next
// ensure, not taken for a pointer.
func TestPersonalEnsureCompletesAnInterruptedCreation(t *testing.T) {
	inst := pointerInstance(t)
	dir, err := EnsureFolder(inst, "docsng")
	require.NoError(t, err)
	half := &vfs.FileDoc{DocID: "half-created", Type: consts.FileType, DocName: "Plan.docs-note", DirID: dir.ID(),
		Mime: docsMime, Class: "application", ByteSize: 0, Pointer: &vfs.Pointer{ExternalID: "doc", Role: "owner"},
		CreatedAt: time.Now(), UpdatedAt: time.Now()}
	require.NoError(t, couchdb.CreateNamedDoc(inst, half))
	_, err = inst.VFS().OpenFile(half)
	require.Error(t, err, "the storage of the interrupted creation is missing")

	require.NoError(t, deliver(batchOf(ensureOf(inst, "doc", "Plan.docs-note", "owner"))))
	stored, err := inst.VFS().FileByID("half-created")
	require.NoError(t, err)
	f, err := inst.VFS().OpenFile(stored)
	require.NoError(t, err, "the next ensure gives the pointer its storage")
	content, err := io.ReadAll(f)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	require.Empty(t, content)
	require.Len(t, pointersOf(t, inst, "doc"), 1)
}

// Two workers creating the same pointer, the first one after losing its lease,
// commit one identity: the second creation is not a suffixed copy.
func TestTwoCreationsOfOnePointer(t *testing.T) {
	inst := pointerInstance(t)
	dir, err := EnsureFolder(inst, "docsng")
	require.NoError(t, err)
	b, err := ParseBatch(batchOf(ensureOf(inst, "doc", "Plan.docs-note", "owner")))
	require.NoError(t, err)
	it := &b.Items[0]
	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	require.NoError(t, createPointer(inst, r, b, it, dir))
	require.NoError(t, createPointer(inst, r, b, it, dir))
	require.Len(t, pointersOf(t, inst, "doc"), 1)
}

// The folder is checked again right before the write: a folder shared since
// EnsureFolder returned does not receive the title.
func TestCreationRechecksTheFolder(t *testing.T) {
	inst := pointerInstance(t)
	dir, err := EnsureFolder(inst, "docsng")
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{dir.ID()}}}}))
	b, err := ParseBatch(batchOf(ensureOf(inst, "doc", "Plan.docs-note", "owner")))
	require.NoError(t, err)
	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	err = createPointer(inst, r, b, &b.Items[0], dir)
	require.ErrorIs(t, err, errUnsafeFolder)
	require.NotErrorIs(t, err, errDefinitive, "the next delivery binds a private folder")
	has, err := r.HasPersonalPointer(docsMime, "doc")
	require.NoError(t, err)
	require.False(t, has)
	require.Empty(t, pointersInDrive(t, inst, "doc"))
}

func pointersInDrive(t *testing.T, inst *instance.Instance, doc string) []*vfs.FileDoc {
	t.Helper()
	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	files, err := r.FindTrustedByExternalID(docsMime, doc, ScopeDrive)
	require.NoError(t, err)
	return files
}

// An app being installed next to a ready one with the same pointers does not
// refuse the commands: only a ready app holds pointers.
func TestOnlyAReadyAppHoldsThePointers(t *testing.T) {
	inst := pointerInstance(t)
	installing := &couchdb.JSONDoc{Type: consts.Apps, M: map[string]interface{}{
		"_id": consts.Apps + "/docs-next", "slug": "docs-next", "state": "installing", "magic_folder": "Docs next",
		"pointers": []interface{}{map[string]interface{}{"mime": docsMime}},
	}}
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, installing))
	require.NoError(t, deliver(batchOf(ensureOf(inst, "doc", "Plan.docs-note", "owner"))))
	require.Len(t, pointersOf(t, inst, "doc"), 1)
}

// The folder of a batch is not read for placement: a batch may leave it out.
func TestABatchWithoutFolder(t *testing.T) {
	inst := pointerInstance(t)
	body := []byte(`{"app":"docs-side-service","mime":"application/vnd.twake.docs","items":[` + ensureOf(inst, "doc", "Plan.docs-note", "owner") + `]}`)
	err := deliver(body)
	require.NoError(t, err)
	require.NotErrorIs(t, err, rabbitmq.ErrMalformed)
	require.Len(t, pointersOf(t, inst, "doc"), 1)
}

// When the ID of the personal pointer is held by the pointer moved into a
// drive, two writers still pick the same next one.
func TestTwoCreationsAfterThePointerLeftForADrive(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	require.NoError(t, deliver(batchOf(ensureOf(inst, "doc", "Plan.docs-note", "owner"))))
	team, err := vfs.Mkdir(fs, "/Team", nil)
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{team.ID()}}}}))
	moved := pointersOf(t, inst, "doc")[0]
	_, err = vfs.ModifyFileMetadata(fs, moved, &vfs.DocPatch{DirID: &team.DocID})
	require.NoError(t, err)

	dir, err := EnsureFolder(inst, "docsng")
	require.NoError(t, err)
	b, err := ParseBatch(batchOf(ensureOf(inst, "doc", "Plan.docs-note", "owner")))
	require.NoError(t, err)
	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	require.NoError(t, createPointer(inst, r, b, &b.Items[0], dir))
	require.NoError(t, createPointer(inst, r, b, &b.Items[0], dir))
	mine, err := r.FindTrustedByExternalID(docsMime, "doc", ScopePersonal)
	require.NoError(t, err)
	require.Len(t, mine, 1, "one personal pointer next to the drive's")
	require.NotEqual(t, moved.ID(), mine[0].ID())
}
