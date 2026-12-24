package pointer

import (
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/stretchr/testify/require"
)

// halfCreated is a pointer whose creation stopped between the Files document
// and its storage.
func halfCreated(t *testing.T, inst *instance.Instance, id, dirID string) *vfs.FileDoc {
	t.Helper()
	half := &vfs.FileDoc{DocID: id, Type: consts.FileType, DocName: "Plan.docs-note", DirID: dirID,
		Mime: docsMime, Class: "application", Pointer: &vfs.Pointer{ExternalID: "doc", Role: "owner"},
		CreatedAt: time.Now(), UpdatedAt: time.Now()}
	require.NoError(t, couchdb.CreateNamedDoc(inst, half))
	return half
}

func requireReadable(t *testing.T, inst *instance.Instance, id string) {
	t.Helper()
	stored, err := inst.VFS().FileByID(id)
	require.NoError(t, err)
	f, err := inst.VFS().OpenFile(stored)
	require.NoError(t, err, "the pointer has its storage")
	content, err := io.ReadAll(f)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	require.Empty(t, content)
}

func TestCompletionFindsThePointerOnALaterPage(t *testing.T) {
	inst := pointerInstance(t)
	root, err := vfs.Mkdir(inst.VFS(), "/Team", nil)
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{root.ID()}}}}))
	// A full page of pointers of the document in a drive comes first.
	for i := range lookupPageSize {
		doc, err := vfs.NewFileDoc(fmt.Sprintf("Copy %d.docs-note", i), root.ID(), 0, nil, docsMime, "", time.Now(), false, false, false, nil)
		require.NoError(t, err)
		doc.SetID(fmt.Sprintf("0000-%03d", i))
		doc.SetNewPointer(vfs.Pointer{ExternalID: "doc"})
		f, err := inst.VFS().CreateFile(doc, nil)
		require.NoError(t, err)
		require.NoError(t, f.Close())
	}
	dir, err := EnsureFolder(inst, "docsng")
	require.NoError(t, err)
	halfCreated(t, inst, "zzzz-half", dir.ID())

	require.NoError(t, deliver(batchOf(ensureOf(inst, "doc", "Plan.docs-note", "owner"))))
	requireReadable(t, inst, "zzzz-half")
}

func TestCompletionWhenThePointerHoldsItsID(t *testing.T) {
	inst := pointerInstance(t)
	dir, err := EnsureFolder(inst, "docsng")
	require.NoError(t, err)
	b, err := ParseBatch(batchOf(ensureOf(inst, "doc", "Plan.docs-note", "owner")))
	require.NoError(t, err)
	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	id, err := r.personalPointerID(docsMime, "doc")
	require.NoError(t, err)
	// Another writer committed the Files document of this ID, not its storage.
	halfCreated(t, inst, id, dir.ID())

	require.NoError(t, createPointer(inst, r, b, &b.Items[0], dir))
	requireReadable(t, inst, id)
}

func TestCompletionKeepsTheFileOnATransientReadFailure(t *testing.T) {
	inst := pointerInstance(t)
	dir, err := EnsureFolder(inst, "docsng")
	require.NoError(t, err)
	half := halfCreated(t, inst, "half-created", dir.ID())
	unavailable := errors.New("storage unavailable")
	openFile = func(vfs.VFS, *vfs.FileDoc) (vfs.File, error) { return nil, unavailable }
	t.Cleanup(func() { openFile = openStorage })

	err = deliver(batchOf(ensureOf(inst, "doc", "Plan.docs-note", "owner")))
	require.ErrorIs(t, err, unavailable, "an uncertain read is tried again, not repaired")
	stored, err := inst.VFS().FileByID("half-created")
	require.NoError(t, err)
	require.Equal(t, half.Rev(), stored.Rev(), "nothing is written")
}
