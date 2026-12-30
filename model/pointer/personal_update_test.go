package pointer

import (
	"fmt"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/stretchr/testify/require"
)

// commandOf is an item on the personal pointer of doc, sent at asOf.
func commandOf(inst *instance.Instance, op Operation, doc string, asOf time.Time, fields string) string {
	return fmt.Sprintf(`{"op":%q,"instance":%q,"externalId":%q,"asOf":%q%s}`, op, inst.Domain, doc, asOf.Format(time.RFC3339Nano), fields)
}

func ensureAt(inst *instance.Instance, doc, name string, asOf time.Time) string {
	return commandOf(inst, OpEnsure, doc, asOf, fmt.Sprintf(`,"name":%q,"role":"editor","trashed":false`, name))
}

func trashedPointers(t *testing.T, inst *instance.Instance, doc string) []*vfs.FileDoc {
	t.Helper()
	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	files, err := r.PersonalPointers(docsMime, doc)
	require.NoError(t, err)
	var trashed []*vfs.FileDoc
	for _, f := range files {
		if f.Trashed {
			trashed = append(trashed, f)
		}
	}
	return trashed
}

func TestPersonalEnsureUpdatesThePointer(t *testing.T) {
	inst := pointerInstance(t)
	t0 := time.Now().Add(-time.Hour).UTC()
	ensure := func(name, role string, asOf time.Time) error {
		return deliver(batchOf(commandOf(inst, OpEnsure, "doc", asOf, fmt.Sprintf(`,"name":%q,"role":%q,"trashed":false`, name, role))))
	}
	require.NoError(t, ensure("Plan.docs-note", "editor", t0))
	created := livePointer(t, inst, "doc")

	require.NoError(t, ensure("Budget.docs-note", "owner", t0.Add(time.Minute)))
	renamed := livePointer(t, inst, "doc")
	require.Equal(t, created.ID(), renamed.ID())
	require.Equal(t, "Budget.docs-note", renamed.DocName)
	require.Equal(t, &vfs.Pointer{ExternalID: "doc", Role: "owner", AsOf: t0.Add(time.Minute)}, renamed.Pointer)
	require.Equal(t, "docs-side-service", renamed.CozyMetadata.UpdatedByApps[0].Slug)

	// An older command changes nothing.
	require.NoError(t, ensure("Plan.docs-note", "editor", t0.Add(30*time.Second)))
	require.Equal(t, renamed.Rev(), livePointer(t, inst, "doc").Rev())
}

func TestPersonalEnsureKeepsASuffixedName(t *testing.T) {
	inst := pointerInstance(t)
	t0 := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, deliver(batchOf(
		ensureOf(inst, "first", "Sans titre.docs-note", "owner"),
		ensureOf(inst, "second", "Sans titre.docs-note", "owner"),
	)))
	require.NoError(t, deliver(batchOf(commandOf(inst, OpEnsure, "second", t0.Add(time.Minute), `,"name":"Sans titre.docs-note","role":"owner"`))))
	require.Equal(t, "Sans titre (2).docs-note", livePointer(t, inst, "second").DocName)
}

func TestPersonalTrashAndRestore(t *testing.T) {
	inst := pointerInstance(t)
	t0 := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, deliver(batchOf(commandOf(inst, OpEnsure, "doc", t0, `,"name":"Plan.docs-note","role":"owner","trashed":false`))))
	folder := livePointer(t, inst, "doc").DirID

	require.NoError(t, deliver(batchOf(commandOf(inst, OpTrash, "doc", t0.Add(time.Minute), ""))))
	require.Empty(t, pointersOf(t, inst, "doc"))
	trashed := trashedPointers(t, inst, "doc")
	require.Len(t, trashed, 1)
	require.Equal(t, "owner", trashed[0].Pointer.Role)

	require.NoError(t, deliver(batchOf(commandOf(inst, OpRestore, "doc", t0.Add(2*time.Minute), ""))))
	restored := livePointer(t, inst, "doc")
	require.Equal(t, folder, restored.DirID)
	require.Equal(t, t0.Add(2*time.Minute), restored.Pointer.AsOf)
}

func TestPersonalEnsureOfADeletedDocument(t *testing.T) {
	inst := pointerInstance(t)
	t0 := time.Now().Add(-time.Hour).UTC()
	deleted := `,"name":"Plan.docs-note","role":"owner","onlyIfExists":true,"trashed":true`
	// The document of a person who never had a pointer: nothing to create.
	require.NoError(t, deliver(batchOf(commandOf(inst, OpEnsure, "doc", t0, deleted))))
	require.Empty(t, trashedPointers(t, inst, "doc"))
	require.Empty(t, pointersOf(t, inst, "doc"))

	require.NoError(t, deliver(batchOf(commandOf(inst, OpEnsure, "doc", t0.Add(time.Minute), `,"name":"Plan.docs-note","role":"owner","trashed":false`))))
	require.NoError(t, deliver(batchOf(commandOf(inst, OpEnsure, "doc", t0.Add(2*time.Minute), deleted))))
	require.Len(t, trashedPointers(t, inst, "doc"), 1)
}

func TestPersonalEnsureLeavesATrashMadeSinceTheRead(t *testing.T) {
	inst := pointerInstance(t)
	t0 := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, deliver(batchOf(commandOf(inst, OpEnsure, "doc", t0, `,"name":"Plan.docs-note","role":"editor","trashed":false`))))
	file := livePointer(t, inst, "doc")
	file.CozyMetadata.UpdatedAt = time.Now() // as the files API records a gesture
	_, err := vfs.TrashFile(inst.VFS(), file)
	require.NoError(t, err)
	// Read by the service before the person trashed it.
	require.NoError(t, deliver(batchOf(commandOf(inst, OpEnsure, "doc", t0.Add(time.Minute), `,"name":"Plan.docs-note","role":"editor","trashed":false`))))
	require.Empty(t, pointersOf(t, inst, "doc"))
	require.Len(t, trashedPointers(t, inst, "doc"), 1)
}

func TestPersonalRemove(t *testing.T) {
	inst := pointerInstance(t)
	t0 := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, deliver(batchOf(commandOf(inst, OpEnsure, "doc", t0.Add(time.Minute), `,"name":"Plan.docs-note","role":"editor"`))))

	// A remove read before the last ensure leaves the pointer.
	require.NoError(t, deliver(batchOf(commandOf(inst, OpRemove, "doc", t0, ""))))
	livePointer(t, inst, "doc")

	trashedCopy, err := vfs.NewFileDoc("Plan (old).docs-note", livePointer(t, inst, "doc").DirID, 0, nil, docsMime, "", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	trashedCopy.SetNewPointer(vfs.Pointer{ExternalID: "doc"})
	f, err := inst.VFS().CreateFile(trashedCopy, nil)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	_, err = vfs.TrashFile(inst.VFS(), trashedCopy)
	require.NoError(t, err)

	require.NoError(t, deliver(batchOf(commandOf(inst, OpRemove, "doc", t0.Add(2*time.Minute), ""))))
	require.Empty(t, pointersOf(t, inst, "doc"))
	require.Empty(t, trashedPointers(t, inst, "doc"), "every pointer of the person goes, the trash included")
}

func TestPersonalCommandsLeaveTheDrives(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	t0 := time.Now().Add(-time.Hour).UTC()
	team, err := vfs.Mkdir(fs, "/Team", nil)
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{team.ID()}}}}))
	write := func(dirID, doc string) *vfs.FileDoc {
		file, err := vfs.NewFileDoc(doc+".docs-note", dirID, 0, nil, docsMime, "", time.Now(), false, false, false, nil)
		require.NoError(t, err)
		file.SetNewPointer(vfs.Pointer{ExternalID: doc})
		f, err := fs.CreateFile(file, nil)
		require.NoError(t, err)
		require.NoError(t, f.Close())
		return file
	}
	trashed, err := vfs.TrashFile(fs, write(team.ID(), "trashed"))
	require.NoError(t, err)
	root := write(consts.RootDirID, "root")
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true, DriveRootType: sharing.DriveRootTypeFile,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{root.ID()}}}}))

	require.NoError(t, deliver(batchOf(
		commandOf(inst, OpRemove, "trashed", t0, ""),
		commandOf(inst, OpRemove, "root", t0, ""),
		commandOf(inst, OpRestore, "trashed", t0, ""),
	)))
	stillTrashed, err := fs.FileByID(trashed.ID())
	require.NoError(t, err)
	require.True(t, stillTrashed.Trashed, "a personal restore leaves the trash of a drive")
	_, err = fs.FileByID(root.ID())
	require.NoError(t, err, "a personal remove leaves a single-file drive root")

	// The owner gets her own pointer, and the drive keeps its own.
	require.NoError(t, deliver(batchOf(ensureAt(inst, "trashed", "Mine.docs-note", t0.Add(time.Minute)))))
	require.Equal(t, "Mine.docs-note", livePointer(t, inst, "trashed").DocName)
	stillTrashed, err = fs.FileByID(trashed.ID())
	require.NoError(t, err)
	require.True(t, stillTrashed.Trashed)
}

func TestPersonalRemoveKeepsAContent(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	t0 := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", t0))))
	pointer := livePointer(t, inst, "doc")
	written := pointer.Clone().(*vfs.FileDoc)
	written.ByteSize, written.MD5Sum = -1, nil
	f, err := fs.CreateFile(written, pointer)
	require.NoError(t, err)
	_, err = f.Write([]byte("notes of mine"))
	require.NoError(t, err)
	require.NoError(t, f.Close())

	require.NoError(t, deliver(batchOf(commandOf(inst, OpRemove, "doc", t0.Add(time.Minute), ""))))
	kept, err := fs.FileByID(pointer.ID())
	require.NoError(t, err, "a file with a content is not destroyed")
	require.Nil(t, kept.Pointer, "it is no pointer any more")
	require.EqualValues(t, len("notes of mine"), kept.ByteSize)
}

func TestPersonalTrashWithoutEffectKeepsItsAsOf(t *testing.T) {
	inst := pointerInstance(t)
	t0 := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", t0))))
	require.NoError(t, deliver(batchOf(commandOf(inst, OpTrash, "doc", t0.Add(time.Minute), ""))))
	// Trashed again, later: nothing moves, the asOf does.
	require.NoError(t, deliver(batchOf(commandOf(inst, OpTrash, "doc", t0.Add(3*time.Minute), ""))))
	require.NoError(t, deliver(batchOf(commandOf(inst, OpRestore, "doc", t0.Add(2*time.Minute), ""))))
	trashed := trashedPointers(t, inst, "doc")
	require.Len(t, trashed, 1, "an older restore changes nothing")
	require.True(t, trashed[0].Pointer.AsOf.Equal(t0.Add(3*time.Minute)))

	// The same command again writes nothing.
	require.NoError(t, deliver(batchOf(commandOf(inst, OpTrash, "doc", t0.Add(3*time.Minute), ""))))
	require.Equal(t, trashed[0].Rev(), trashedPointers(t, inst, "doc")[0].Rev())
}

func TestPersonalEnsureTrashesAfterTheStackLag(t *testing.T) {
	inst := pointerInstance(t)
	// Read long ago, applied now: the pointer is dated by its command.
	t0 := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", t0))))
	require.NoError(t, deliver(batchOf(commandOf(inst, OpEnsure, "doc", t0.Add(5*time.Second),
		`,"name":"Plan.docs-note","role":"editor","onlyIfExists":true,"trashed":true`))))
	require.Len(t, trashedPointers(t, inst, "doc"), 1)
}

func TestPersonalNameFollowsTheApp(t *testing.T) {
	inst := pointerInstance(t)
	t0 := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", t0))))
	_, err := vfs.ModifyFileMetadata(inst.VFS(), livePointer(t, inst, "doc"), &vfs.DocPatch{Name: ptr("Mine.docs-note")})
	require.NoError(t, err)
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", t0.Add(time.Minute)))))
	require.Equal(t, "Plan.docs-note", livePointer(t, inst, "doc").DocName)
}

func TestPersonalRemoveInATrashedFolder(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	t0 := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", t0))))
	folder, err := vfs.Mkdir(fs, "/Projects", nil)
	require.NoError(t, err)
	pointer := livePointer(t, inst, "doc")
	_, err = vfs.ModifyFileMetadata(fs, pointer, &vfs.DocPatch{DirID: &folder.DocID})
	require.NoError(t, err)
	_, err = vfs.TrashDir(fs, folder)
	require.NoError(t, err)

	require.NoError(t, deliver(batchOf(commandOf(inst, OpRemove, "doc", t0.Add(time.Minute), ""))))
	_, err = fs.FileByID(pointer.ID())
	require.Error(t, err, "the pointer in a trashed folder of the person goes too")
}
