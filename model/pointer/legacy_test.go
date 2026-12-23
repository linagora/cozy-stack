package pointer

import (
	"fmt"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

func TestAdoptLegacyPointers(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	const mime = "application/vnd.twake.docs"
	asOf := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	save := func(id, app, fileMime string, meta vfs.Metadata) {
		t.Helper()
		cozyMetadata := vfs.NewCozyMetadata(inst.PageURL("/", nil))
		cozyMetadata.CreatedByApp = app
		file := &vfs.FileDoc{DocID: id, Type: consts.FileType, DocName: id, DirID: consts.RootDirID, Mime: fileMime,
			Metadata: meta, CozyMetadata: cozyMetadata}
		require.NoError(t, couchdb.CreateNamedDoc(inst, file))
	}
	legacy := func(doc string) vfs.Metadata {
		return vfs.Metadata{"externalId": doc, "externalRole": "editor", "externalAsOf": asOf.Format(time.RFC3339Nano)}
	}
	// More than a page, and one document across the end of the first page.
	for i := range 120 {
		save(fmt.Sprintf("file-%03d", i), "docs-side-service", mime, legacy(fmt.Sprintf("doc-%03d", i)))
	}
	save("file-099-again", "docs-side-service", mime, legacy("doc-099"))
	save("uploaded", "drive", mime, legacy("doc-uploaded"))
	save("other-type", "docs-side-service", "text/plain", legacy("doc-text"))
	copied := legacy("doc-copy")
	copied["externalCopyOf"] = "file-000"
	save("copy", "docs-side-service", mime, copied)

	planned, err := AdoptLegacyPointers(inst, mime, "docs-side-service", true)
	require.NoError(t, err)
	require.Len(t, planned, 121)
	var untouched vfs.FileDoc
	require.NoError(t, couchdb.GetDoc(inst, consts.Files, "file-000", &untouched))
	require.Nil(t, untouched.Pointer, "a dry run writes nothing")

	adopted, err := AdoptLegacyPointers(inst, mime, "docs-side-service", false)
	require.NoError(t, err)
	require.ElementsMatch(t, planned, adopted)
	var file vfs.FileDoc
	require.NoError(t, couchdb.GetDoc(inst, consts.Files, "file-099-again", &file))
	require.Equal(t, &vfs.Pointer{ExternalID: "doc-099", Role: "editor", AsOf: asOf}, file.Pointer)
	for _, id := range []string{"uploaded", "other-type", "copy"} {
		var left vfs.FileDoc
		require.NoError(t, couchdb.GetDoc(inst, consts.Files, id, &left))
		require.Nil(t, left.Pointer, id)
	}

	again, err := AdoptLegacyPointers(inst, mime, "docs-side-service", false)
	require.NoError(t, err)
	require.Empty(t, again, "a second run changes nothing")
}

func TestBindLegacyFolder(t *testing.T) {
	inst := docsInstance(t, "Docs")
	docs, err := vfs.Mkdir(inst.VFS(), "/Docs", nil)
	require.NoError(t, err)
	cozyMetadata := vfs.NewCozyMetadata(inst.PageURL("/", nil))
	cozyMetadata.CreatedByApp = "docs-side-service"
	file := &vfs.FileDoc{DocID: "legacy", Type: consts.FileType, DocName: "Plan.docs-note", DirID: docs.ID(),
		Mime: "application/vnd.twake.docs", Metadata: vfs.Metadata{"externalId": "doc"}, CozyMetadata: cozyMetadata}
	require.NoError(t, couchdb.CreateNamedDoc(inst, file))

	ids, err := AdoptLegacyPointers(inst, "application/vnd.twake.docs", "docs-side-service", false)
	require.NoError(t, err)
	planned, err := BindLegacyFolder(inst, "docs", ids, true)
	require.NoError(t, err)
	require.Equal(t, docs.ID(), planned.ID())
	bound, err := BindLegacyFolder(inst, "docs", ids, false)
	require.NoError(t, err)
	require.Equal(t, docs.ID(), bound.ID())
	dir, err := EnsureFolder(inst, "docs")
	require.NoError(t, err)
	require.Equal(t, docs.ID(), dir.ID(), "the new pointers go to the folder of the old ones")
	again, err := BindLegacyFolder(inst, "docs", ids, false)
	require.NoError(t, err)
	require.Nil(t, again, "a bound app keeps its folder")
}
