package pointer

import (
	"encoding/json"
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

func syncOf(inst *instance.Instance, asOf time.Time, wanted ...Wanted) string {
	if wanted == nil {
		wanted = []Wanted{} // the wire form of a person without documents
	}
	raw, _ := json.Marshal(wanted)
	return fmt.Sprintf(`{"op":"sync","instance":%q,"scope":"personal","asOf":%q,"wanted":%s}`, inst.Domain, asOf.Format(time.RFC3339Nano), raw)
}

// pointerFile writes a personal pointer as a person would have it.
func pointerFile(t *testing.T, inst *instance.Instance, dirID, name, doc string) *vfs.FileDoc {
	t.Helper()
	file, err := vfs.NewFileDoc(name, dirID, 0, nil, docsMime, "", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	file.SetNewPointer(vfs.Pointer{ExternalID: doc, Role: "editor"})
	// Dated now, as the files API dates what a person writes.
	file.CozyMetadata = vfs.NewCozyMetadata(inst.PageURL("/", nil))
	f, err := inst.VFS().CreateFile(file, nil)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	return file
}

func TestPersonalSync(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	t0 := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, deliver(batchOf(
		ensureAt(inst, "kept", "Kept.docs-note", t0),
		ensureAt(inst, "renamed", "Old.docs-note", t0),
		ensureAt(inst, "gone", "Gone.docs-note", t0),
	)))
	kept := livePointer(t, inst, "kept")
	pointerFile(t, inst, kept.DirID, "Kept again.docs-note", "kept")
	team, err := vfs.Mkdir(fs, "/Team", nil)
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{team.ID()}}}}))
	inDrive := pointerFile(t, inst, team.ID(), "Gone.docs-note", "gone")

	syncedAt := time.Now().UTC()
	require.NoError(t, deliver(batchOf(syncOf(inst, syncedAt,
		Wanted{DocExternalID: "kept", Name: "Kept.docs-note", Role: "editor"},
		Wanted{DocExternalID: "renamed", Name: "New.docs-note", Role: "owner"},
		Wanted{DocExternalID: "new", Name: "New one.docs-note", Role: "reader"},
		Wanted{DocExternalID: "never", Name: "Deleted.docs-note", Role: "owner", OnlyIfExists: true},
	))))

	// The second file of the document goes; the first one, unchanged, is not written.
	require.Equal(t, kept.Rev(), livePointer(t, inst, "kept").Rev())
	require.Equal(t, "New.docs-note", livePointer(t, inst, "renamed").DocName)
	require.Equal(t, "owner", livePointer(t, inst, "renamed").Pointer.Role)
	require.Equal(t, "reader", livePointer(t, inst, "new").Pointer.Role)
	require.Empty(t, pointersOf(t, inst, "never"))
	gone := pointersOf(t, inst, "gone")
	require.Len(t, gone, 1, "the pointer of the drive stays")
	require.Equal(t, inDrive.ID(), gone[0].ID())

	mark, err := readSyncMark(inst, docsMime)
	require.NoError(t, err)
	require.True(t, mark.Equal(syncedAt))

	// Read before the sync: stale, whatever it asks.
	before := syncedAt.Add(-time.Minute)
	require.NoError(t, deliver(batchOf(
		ensureAt(inst, "gone", "Gone.docs-note", before),
		commandOf(inst, OpRemove, "kept", before, ""),
	)))
	require.Len(t, pointersOf(t, inst, "gone"), 1)
	livePointer(t, inst, "kept")
}

func TestPersonalSyncKeepsAPointerChangedSinceTheRead(t *testing.T) {
	inst := pointerInstance(t)
	readAt := time.Now().Add(-time.Minute).UTC()
	// Made by a person after the service read the wanted state.
	pointerFile(t, inst, consts.RootDirID, "Mine.docs-note", "mine")
	require.NoError(t, deliver(batchOf(syncOf(inst, readAt, Wanted{DocExternalID: "other", Name: "Other.docs-note", Role: "editor"}))))
	require.Len(t, pointersOf(t, inst, "mine"), 1)
}

func TestSyncMarkOnlyMovesForward(t *testing.T) {
	inst := pointerInstance(t)
	t0 := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, writeSyncMark(inst, docsMime, t0))
	require.NoError(t, writeSyncMark(inst, docsMime, t0.Add(-time.Minute)))
	mark, err := readSyncMark(inst, docsMime)
	require.NoError(t, err)
	require.True(t, mark.Equal(t0))
	require.NoError(t, writeSyncMark(inst, docsMime, t0.Add(time.Minute)))
	mark, err = readSyncMark(inst, docsMime)
	require.NoError(t, err)
	require.True(t, mark.Equal(t0.Add(time.Minute)))
}

func TestAllPersonalPointersPages(t *testing.T) {
	inst := pointerInstance(t)
	save := func(id, doc string) {
		require.NoError(t, couchdb.CreateNamedDoc(inst, &vfs.FileDoc{DocID: id, Type: consts.FileType, DocName: id,
			DirID: consts.RootDirID, Mime: docsMime, Pointer: &vfs.Pointer{ExternalID: doc}}))
	}
	for i := range 150 {
		save(fmt.Sprintf("file-%03d", i), fmt.Sprintf("doc-%03d", i))
	}
	// A document whose files span the end of the first page.
	for i := range 3 {
		save(fmt.Sprintf("extra-%d", i), "doc-099")
	}
	r, err := NewScopeResolver(inst)
	require.NoError(t, err)
	all, err := r.AllPersonalPointers(docsMime)
	require.NoError(t, err)
	require.Len(t, all, 150)
	require.Len(t, all["doc-099"], 4)
	require.Len(t, all["doc-149"], 1)
}

func TestPersonalSyncLeavesWhatItMustNotRemove(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	t0 := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "written", "Written.docs-note", t0))))
	pointer := livePointer(t, inst, "written")
	written := pointer.Clone().(*vfs.FileDoc)
	written.ByteSize, written.MD5Sum = -1, nil
	f, err := fs.CreateFile(written, pointer)
	require.NoError(t, err)
	_, err = f.Write([]byte("notes of mine"))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	team, err := vfs.Mkdir(fs, "/Team", nil)
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{team.ID()}}}}))
	fromDrive, err := vfs.TrashFile(fs, pointerFile(t, inst, team.ID(), "Drive.docs-note", "drive"))
	require.NoError(t, err)
	root := pointerFile(t, inst, consts.RootDirID, "Root.docs-note", "root")
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Drive: true, DriveRootType: sharing.DriveRootTypeFile,
		Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{root.ID()}}}}))
	lost, err := vfs.Mkdir(fs, "/Lost", nil)
	require.NoError(t, err)
	pointerFile(t, inst, lost.ID(), "Orphan.docs-note", "orphan")
	require.NoError(t, couchdb.DeleteDoc(inst, lost))

	require.NoError(t, deliver(batchOf(syncOf(inst, time.Now().UTC(), Wanted{DocExternalID: "other", Name: "Other.docs-note", Role: "editor"}))))
	kept, err := fs.FileByID(pointer.ID())
	require.NoError(t, err, "a file with a content is not destroyed")
	require.Nil(t, kept.Pointer)
	_, err = fs.FileByID(fromDrive.ID())
	require.NoError(t, err, "the trash of a drive stays")
	_, err = fs.FileByID(root.ID())
	require.NoError(t, err, "a single-file drive root stays")
}

func TestPersonalRemoveLeavesATombstone(t *testing.T) {
	inst := pointerInstance(t)
	t0 := time.Now().Add(-time.Hour).UTC()
	ensure := ensureAt(inst, "doc", "Plan.docs-note", t0)
	require.NoError(t, deliver(batchOf(ensure)))
	require.NoError(t, deliver(batchOf(commandOf(inst, OpRemove, "doc", t0.Add(time.Minute), ""))))
	require.Empty(t, pointersOf(t, inst, "doc"))
	// Read before the remove, delivered after it: nothing comes back.
	require.NoError(t, deliver(batchOf(ensure)))
	require.Empty(t, pointersOf(t, inst, "doc"))
	// Given again later, the document gets its pointer.
	require.NoError(t, deliver(batchOf(ensureAt(inst, "doc", "Plan.docs-note", t0.Add(2*time.Minute)))))
	livePointer(t, inst, "doc")

	// A sync makes the tombstone useless.
	require.NoError(t, deliver(batchOf(syncOf(inst, t0.Add(3*time.Minute), Wanted{DocExternalID: "doc", Name: "Plan.docs-note", Role: "editor"}))))
	removed, err := readAsOf(inst, tombstoneID(docsMime, "doc"))
	require.NoError(t, err)
	require.True(t, removed.IsZero())
}

func TestPersonalSyncInATrashedFolder(t *testing.T) {
	inst := pointerInstance(t)
	fs := inst.VFS()
	t0 := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "gone", "Gone.docs-note", t0))))
	folder, err := vfs.Mkdir(fs, "/Projects", nil)
	require.NoError(t, err)
	pointer := livePointer(t, inst, "gone")
	_, err = vfs.ModifyFileMetadata(fs, pointer, &vfs.DocPatch{DirID: &folder.DocID})
	require.NoError(t, err)
	_, err = vfs.TrashDir(fs, folder)
	require.NoError(t, err)

	require.NoError(t, deliver(batchOf(syncOf(inst, t0.Add(time.Minute), Wanted{DocExternalID: "other", Name: "Other.docs-note", Role: "editor"}))))
	_, err = fs.FileByID(pointer.ID())
	require.Error(t, err, "a pointer no longer wanted goes, in a trashed folder too")
}

func TestPersonalSyncOfAPersonWithoutDocuments(t *testing.T) {
	inst := pointerInstance(t)
	t0 := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, deliver(batchOf(ensureAt(inst, "a", "A.docs-note", t0), ensureAt(inst, "b", "B.docs-note", t0))))
	// What the side service sends to a person Docs gives no entry point.
	require.NoError(t, deliver(batchOf(syncOf(inst, t0.Add(time.Minute)))))
	require.Empty(t, pointersOf(t, inst, "a"))
	require.Empty(t, pointersOf(t, inst, "b"))
}
