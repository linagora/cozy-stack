package pointer

import (
	"fmt"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/stretchr/testify/require"
)

// namedPointer writes a personal pointer under a chosen file ID, to place it
// in the order of a lookup.
func namedPointer(t *testing.T, inst *instance.Instance, dirID, id, doc string) *vfs.FileDoc {
	t.Helper()
	file, err := vfs.NewFileDoc(id+".docs-note", dirID, 0, nil, docsMime, "", time.Now().Add(-time.Hour), false, false, false, nil)
	require.NoError(t, err)
	file.SetID(id)
	file.SetNewPointer(vfs.Pointer{ExternalID: doc, Role: "editor"})
	file.CozyMetadata = vfs.NewCozyMetadata(inst.PageURL("/", nil))
	file.CozyMetadata.UpdatedAt = time.Now().Add(-time.Hour)
	f, err := inst.VFS().CreateFile(file, nil)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	return file
}

func TestSyncRequiresAnExplicitWanted(t *testing.T) {
	inst := pointerInstance(t)
	require.NoError(t, deliver(batchOf(ensureOf(inst, "doc", "Plan.docs-note", "owner"))))
	at := time.Now().UTC().Format(time.RFC3339Nano)
	for name, item := range map[string]string{
		"missing": fmt.Sprintf(`{"op":"sync","instance":%q,"scope":"personal","asOf":%q}`, inst.Domain, at),
		"null":    fmt.Sprintf(`{"op":"sync","instance":%q,"scope":"personal","asOf":%q,"wanted":null}`, inst.Domain, at),
	} {
		t.Run(name, func(t *testing.T) {
			require.ErrorIs(t, deliver(batchOf(item)), rabbitmq.ErrMalformed)
			require.Len(t, pointersOf(t, inst, "doc"), 1, "nothing is removed")
		})
	}
	empty := fmt.Sprintf(`{"op":"sync","instance":%q,"scope":"personal","asOf":%q,"wanted":[]}`, inst.Domain, at)
	require.NoError(t, deliver(batchOf(empty)))
	require.Empty(t, pointersOf(t, inst, "doc"), "an explicit empty list removes them all")
}

// Two document IDs that differ by their bytes but collate equally ("id" and
// "i\u200bd"), on both sides of the end of a page of the inventory.
func TestSyncInventoryAcrossACollationGroup(t *testing.T) {
	inst := pointerInstance(t)
	dir, err := EnsureFolder(inst, "docsng")
	require.NoError(t, err)
	var wanted []Wanted
	for i := range lookupPageSize - 1 {
		doc := fmt.Sprintf("a%03d", i)
		namedPointer(t, inst, dir.ID(), fmt.Sprintf("file-%03d", i), doc)
		wanted = append(wanted, Wanted{DocExternalID: doc, Name: fmt.Sprintf("file-%03d.docs-note", i), Role: "editor"})
	}
	// The page ends with "id"; "i\u200bd" comes after it, by its file ID.
	plain := namedPointer(t, inst, dir.ID(), "xid-1", "id")
	hidden := namedPointer(t, inst, dir.ID(), "xid-2", "i\u200bd")
	wanted = append(wanted, Wanted{DocExternalID: "id", Name: "xid-1.docs-note", Role: "editor"})

	require.NoError(t, deliver(batchOf(syncOf(inst, time.Now().UTC(), wanted...))))
	_, err = inst.VFS().FileByID(plain.ID())
	require.NoError(t, err, "the wanted pointer stays")
	_, err = inst.VFS().FileByID(hidden.ID())
	require.Error(t, err, "the pointer after the end of the page is in the inventory, and is not wanted")
}

// The same pair, both in the page: each file is seen once, and a wanted file
// is not removed as a second copy of itself.
func TestSyncKeepsBothFilesOfACollationGroup(t *testing.T) {
	inst := pointerInstance(t)
	dir, err := EnsureFolder(inst, "docsng")
	require.NoError(t, err)
	var wanted []Wanted
	for i := range lookupPageSize - 2 {
		doc := fmt.Sprintf("a%03d", i)
		namedPointer(t, inst, dir.ID(), fmt.Sprintf("file-%03d", i), doc)
		wanted = append(wanted, Wanted{DocExternalID: doc, Name: fmt.Sprintf("file-%03d.docs-note", i), Role: "editor"})
	}
	// "i\u200bd" first by its file ID, "id" last of the page.
	hidden := namedPointer(t, inst, dir.ID(), "xid-1", "i\u200bd")
	plain := namedPointer(t, inst, dir.ID(), "xid-2", "id")
	wanted = append(wanted,
		Wanted{DocExternalID: "i\u200bd", Name: "xid-1.docs-note", Role: "editor"},
		Wanted{DocExternalID: "id", Name: "xid-2.docs-note", Role: "editor"})

	require.NoError(t, deliver(batchOf(syncOf(inst, time.Now().UTC(), wanted...))))
	for _, f := range []*vfs.FileDoc{hidden, plain} {
		_, err = inst.VFS().FileByID(f.ID())
		require.NoError(t, err, "both wanted pointers stay")
	}
}
