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
	require.Equal(t, docs.ID(), boundFolder(t, inst))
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
	require.Equal(t, docs.ID(), boundFolder(t, inst))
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
	require.Equal(t, docs.ID(), boundFolder(t, inst))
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

func boundFolder(t *testing.T, inst *instance.Instance) string {
	t.Helper()
	var binding couchdb.JSONDoc
	err := couchdb.GetDoc(inst, consts.PointerFolders, "docs", &binding)
	if couchdb.IsNotFoundError(err) {
		return ""
	}
	require.NoError(t, err)
	id, _ := binding.M["directory_id"].(string)
	return id
}

// A file the filters reject is left even when its ID is approved; a file of
// the folder shared by its ID, whose metadata another member may write, is
// left too.
func TestAdoptLegacyPointersLeavesWhatTheFiltersReject(t *testing.T) {
	inst := docsInstance(t, "Docs")
	docs, err := vfs.Mkdir(inst.VFS(), "/Docs", nil)
	require.NoError(t, err)
	saveLegacy(t, inst, "legacy", docs.ID(), "docs-side-service", legacyMime, legacyMeta("doc"))
	saveLegacy(t, inst, "uploaded", docs.ID(), "drive", legacyMime, legacyMeta("doc-uploaded"))
	saveLegacy(t, inst, "other-type", docs.ID(), "docs-side-service", "text/plain", legacyMeta("doc-text"))
	copied := legacyMeta("doc-copy")
	copied["externalCopyOf"] = "legacy"
	saveLegacy(t, inst, "copy", docs.ID(), "docs-side-service", legacyMime, copied)
	saveLegacy(t, inst, "shared", docs.ID(), "docs-side-service", legacyMime, legacyMeta("doc-shared"))
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, &couchdb.JSONDoc{Type: consts.Shared,
		M: map[string]interface{}{"_id": consts.Files + "/shared", "infos": map[string]interface{}{}}}))

	adoption, err := AdoptLegacyPointers(inst, legacyMime, "docs-side-service", "docs",
		[]string{"legacy", "uploaded", "other-type", "copy", "shared"}, false)
	require.NoError(t, err)
	require.Equal(t, []string{"legacy"}, adoption.Adopted)
	for _, id := range []string{"uploaded", "other-type", "copy", "shared"} {
		require.Nil(t, pointerOfFile(t, inst, id), id)
	}
}

// A folder of the app shared, or published by a link, is not private:
// nothing is adopted or bound.
func TestAdoptLegacyPointersInASharedFolder(t *testing.T) {
	inst := docsInstance(t, "Docs")
	docs, err := vfs.Mkdir(inst.VFS(), "/Docs", nil)
	require.NoError(t, err)
	saveLegacy(t, inst, "legacy", docs.ID(), "docs-side-service", legacyMime, legacyMeta("doc"))
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Description: "Docs",
		Rules: []sharing.Rule{{Title: "Docs", DocType: consts.Files, Values: []string{docs.ID()}}}}))

	adoption, err := AdoptLegacyPointers(inst, legacyMime, "docs-side-service", "docs", []string{"legacy"}, false)
	require.NoError(t, err)
	require.Nil(t, adoption.Folder)
	require.Nil(t, pointerOfFile(t, inst, "legacy"))
	require.Empty(t, boundFolder(t, inst))
}

// A binding left without a folder (EnsureFolder detaches a folder it can no
// longer use) is no folder: the run binds this one, and an apply without
// any file binds it too.
func TestAdoptLegacyPointersBindsOverAnEmptyBinding(t *testing.T) {
	inst := docsInstance(t, "Docs")
	docs, err := vfs.Mkdir(inst.VFS(), "/Docs", nil)
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, &couchdb.JSONDoc{Type: consts.PointerFolders,
		M: map[string]interface{}{"_id": "docs", "directory_id": ""}}))

	adoption, err := AdoptLegacyPointers(inst, legacyMime, "docs-side-service", "docs", nil, false)
	require.NoError(t, err)
	require.Empty(t, adoption.Adopted)
	require.Equal(t, docs.ID(), boundFolder(t, inst))
}
