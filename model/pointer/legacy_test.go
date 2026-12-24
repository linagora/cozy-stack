package pointer

import (
	"fmt"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/stretchr/testify/require"
)

const legacyMime = "application/vnd.twake.docs"

var legacyAsOf = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

func legacyMeta(doc string) vfs.Metadata {
	return vfs.Metadata{"externalId": doc, "externalRole": "editor", "externalAsOf": legacyAsOf.Format(time.RFC3339Nano)}
}

func saveLegacy(t *testing.T, inst *instance.Instance, id, dirID, writer, mime string, meta vfs.Metadata) {
	t.Helper()
	cozyMetadata := vfs.NewCozyMetadata(inst.PageURL("/", nil))
	cozyMetadata.CreatedByApp = writer
	file := &vfs.FileDoc{DocID: id, Type: consts.FileType, DocName: id, DirID: dirID, Mime: mime,
		Metadata: meta, CozyMetadata: cozyMetadata}
	require.NoError(t, couchdb.CreateNamedDoc(inst, file))
}

func pointerOfFile(t *testing.T, inst *instance.Instance, id string) *vfs.Pointer {
	t.Helper()
	var file vfs.FileDoc
	require.NoError(t, couchdb.GetDoc(inst, consts.Files, id, &file))
	return file.Pointer
}

func TestAdoptLegacyPointers(t *testing.T) {
	inst := docsInstance(t, "Docs")
	docs, err := vfs.Mkdir(inst.VFS(), "/Docs", nil)
	require.NoError(t, err)
	// More than a page, with two document IDs CouchDB collates equally.
	for i := range 120 {
		saveLegacy(t, inst, fmt.Sprintf("file-%03d", i), docs.ID(), "docs-side-service", legacyMime, legacyMeta(fmt.Sprintf("doc-%03d", i)))
	}
	saveLegacy(t, inst, "file-plain", docs.ID(), "docs-side-service", legacyMime, legacyMeta("id"))
	saveLegacy(t, inst, "file-hidden", docs.ID(), "docs-side-service", legacyMime, legacyMeta("i\u200bd"))
	saveLegacy(t, inst, "uploaded", docs.ID(), "drive", legacyMime, legacyMeta("doc-uploaded"))
	saveLegacy(t, inst, "other-type", docs.ID(), "docs-side-service", "text/plain", legacyMeta("doc-text"))
	copied := legacyMeta("doc-copy")
	copied["externalCopyOf"] = "file-000"
	saveLegacy(t, inst, "copy", docs.ID(), "docs-side-service", legacyMime, copied)
	// Out of the folder of the app: moved by a person, or received.
	saveLegacy(t, inst, "elsewhere", consts.RootDirID, "docs-side-service", legacyMime, legacyMeta("doc-elsewhere"))

	planned, err := AdoptLegacyPointers(inst, legacyMime, "docs-side-service", "docs", nil, true)
	require.NoError(t, err)
	require.Len(t, planned.Adopted, 122)
	seen := map[string]bool{}
	for _, id := range planned.Adopted {
		require.False(t, seen[id], "%s listed twice", id)
		seen[id] = true
	}
	require.Equal(t, docs.ID(), planned.Folder.ID())
	require.Nil(t, pointerOfFile(t, inst, "file-000"), "a dry run writes nothing")
	var binding couchdb.JSONDoc
	require.True(t, couchdb.IsNotFoundError(couchdb.GetDoc(inst, consts.PointerFolders, "docs", &binding)), "nor binds")

	adopted, err := AdoptLegacyPointers(inst, legacyMime, "docs-side-service", "docs", planned.Adopted, false)
	require.NoError(t, err)
	require.ElementsMatch(t, planned.Adopted, adopted.Adopted)
	require.True(t, adopted.Bound)
	require.Equal(t, &vfs.Pointer{ExternalID: "i\u200bd", Role: "editor", AsOf: legacyAsOf}, pointerOfFile(t, inst, "file-hidden"))
	for _, id := range []string{"uploaded", "other-type", "copy", "elsewhere"} {
		require.Nil(t, pointerOfFile(t, inst, id), id)
	}
	dir, err := EnsureFolder(inst, "docs")
	require.NoError(t, err)
	require.Equal(t, docs.ID(), dir.ID(), "the new pointers go to the folder of the old ones")

	again, err := AdoptLegacyPointers(inst, legacyMime, "docs-side-service", "docs", planned.Adopted, false)
	require.NoError(t, err)
	require.Empty(t, again.Adopted, "a second run changes nothing")
	require.True(t, again.Bound)
}

// The files adopted, a failed binding, then a second run binds the folder.
func TestAdoptLegacyPointersBindsOnASecondRun(t *testing.T) {
	inst := docsInstance(t, "Docs")
	docs, err := vfs.Mkdir(inst.VFS(), "/Docs", nil)
	require.NoError(t, err)
	saveLegacy(t, inst, "legacy", docs.ID(), "docs-side-service", legacyMime, legacyMeta("doc"))
	// As if the run stopped after the last update of a file.
	file := &vfs.FileDoc{}
	require.NoError(t, couchdb.GetDoc(inst, consts.Files, "legacy", file))
	file.Pointer = &vfs.Pointer{ExternalID: "doc"}
	require.NoError(t, couchdb.UpdateDoc(inst, file))

	adoption, err := AdoptLegacyPointers(inst, legacyMime, "docs-side-service", "docs", []string{"legacy"}, false)
	require.NoError(t, err)
	require.Empty(t, adoption.Adopted)
	require.True(t, adoption.Bound)
	dir, err := EnsureFolder(inst, "docs")
	require.NoError(t, err)
	require.Equal(t, docs.ID(), dir.ID())
}

func TestAdoptLegacyPointersWithoutTheFolder(t *testing.T) {
	inst := docsInstance(t, "Docs")
	saveLegacy(t, inst, "legacy", consts.RootDirID, "docs-side-service", legacyMime, legacyMeta("doc"))
	adoption, err := AdoptLegacyPointers(inst, legacyMime, "docs-side-service", "docs", []string{"legacy"}, false)
	require.NoError(t, err)
	require.Nil(t, adoption.Folder)
	require.Empty(t, adoption.Adopted)
	require.Nil(t, pointerOfFile(t, inst, "legacy"))
}

// An apply adopts the files approved only, and a folder of the app bound
// elsewhere refuses the run before any write.
func TestAdoptLegacyPointersApprovedOnly(t *testing.T) {
	inst := docsInstance(t, "Docs")
	docs, err := vfs.Mkdir(inst.VFS(), "/Docs", nil)
	require.NoError(t, err)
	saveLegacy(t, inst, "approved", docs.ID(), "docs-side-service", legacyMime, legacyMeta("doc-1"))
	saveLegacy(t, inst, "unlisted", docs.ID(), "docs-side-service", legacyMime, legacyMeta("doc-2"))
	adoption, err := AdoptLegacyPointers(inst, legacyMime, "docs-side-service", "docs", []string{"approved"}, false)
	require.NoError(t, err)
	require.Equal(t, []string{"approved"}, adoption.Adopted)
	require.Nil(t, pointerOfFile(t, inst, "unlisted"))

	other := docsInstance(t, "Docs")
	odocs, err := vfs.Mkdir(other.VFS(), "/Docs", nil)
	require.NoError(t, err)
	saveLegacy(t, other, "legacy", odocs.ID(), "docs-side-service", legacyMime, legacyMeta("doc"))
	elsewhere, err := vfs.Mkdir(other.VFS(), "/Elsewhere", nil)
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateNamedDocWithDB(other, &couchdb.JSONDoc{Type: consts.PointerFolders,
		M: map[string]interface{}{"_id": "docs", "directory_id": elsewhere.ID()}}))
	_, err = AdoptLegacyPointers(other, legacyMime, "docs-side-service", "docs", []string{"legacy"}, false)
	require.ErrorIs(t, err, ErrLegacyFolderBoundElsewhere)
	require.Nil(t, pointerOfFile(t, other, "legacy"), "nothing written")
}
