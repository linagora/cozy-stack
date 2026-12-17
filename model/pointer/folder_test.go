package pointer

import (
	"testing"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	build "github.com/cozy/cozy-stack/pkg/config"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

func docsInstance(t *testing.T, name string) *instance.Instance {
	t.Helper()
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	inst.Locale = "fr"
	manifest := &couchdb.JSONDoc{Type: consts.Apps, M: map[string]interface{}{
		"_id": consts.Apps + "/docs", "slug": "docs", "state": "ready", "magic_folder": name,
		"locales": map[string]interface{}{"fr": map[string]interface{}{"magic_folder": "Documents"}},
	}}
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, manifest))
	return inst
}

func TestDocsFolder(t *testing.T) {
	inst := docsInstance(t, "Docs")
	fs := inst.VFS()
	existing, err := vfs.Mkdir(fs, "/Documents", nil)
	require.NoError(t, err)
	existing.AddReferencedBy(couchdb.DocReference{Type: consts.Apps, ID: consts.Apps + "/docs"})
	require.NoError(t, couchdb.UpdateDoc(inst, existing))
	drive := &sharing.Sharing{Owner: true, Active: true, Drive: true, Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{existing.ID()}}}}
	require.NoError(t, couchdb.CreateDoc(inst, drive))
	f, err := vfs.Create(fs, "/Documents (1)")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	type result struct {
		dir *vfs.DirDoc
		err error
	}
	results := make(chan result, 2)
	for range 2 {
		go func() { dir, err := EnsureDocsFolder(inst); results <- result{dir, err} }()
	}
	first, second := <-results, <-results
	require.NoError(t, first.err)
	require.NoError(t, second.err)
	require.Equal(t, "/Documents (2)", first.dir.Fullpath)
	require.Equal(t, first.dir.ID(), second.dir.ID())
	unchanged, err := fs.DirByID(existing.ID())
	require.NoError(t, err)
	require.Equal(t, existing.Rev(), unchanged.Rev())
	_, err = fs.FileByPath("/Documents (1)")
	require.NoError(t, err)
	inst.Locale = "en"
	again, err := EnsureDocsFolder(inst)
	require.NoError(t, err)
	require.Equal(t, first.dir.ID(), again.ID())
	drive.Rules[0].Values = []string{again.ID()}
	require.NoError(t, couchdb.UpdateDoc(inst, drive))
	got, err := EnsureDocsFolder(inst)
	require.NoError(t, err)
	require.NotEqual(t, again.ID(), got.ID())
	require.Equal(t, "/Docs", got.Fullpath)
	old, err := fs.DirByID(again.ID())
	require.NoError(t, err)
	require.Equal(t, again.Rev(), old.Rev())
}

func TestDocsFolderLink(t *testing.T) {
	inst := docsInstance(t, "Docs")
	inst.Locale = "nl"
	dir, err := EnsureDocsFolder(inst)
	require.NoError(t, err)
	require.Equal(t, "/Docs", dir.Fullpath)
	fs := inst.VFS()
	parent, err := vfs.Mkdir(fs, "/Private", nil)
	require.NoError(t, err)
	parent.AddReferencedBy(couchdb.DocReference{Type: consts.Apps, ID: "example"})
	require.NoError(t, couchdb.UpdateDoc(inst, parent))
	id, name := parent.ID(), "Personal"
	moved, err := vfs.ModifyDirMetadata(fs, dir, &vfs.DocPatch{DirID: &id, Name: &name})
	require.NoError(t, err)
	again, err := EnsureDocsFolder(inst)
	require.NoError(t, err)
	require.Equal(t, dir.ID(), again.ID())
	require.Equal(t, "/Private/Personal", again.Fullpath)
	link := &permission.Permission{Type: permission.TypeShareByLink, Codes: map[string]string{"email": "token"}, Permissions: permission.Set{{Type: "io.cozy.*", Selector: "referenced_by", Values: []string{"example"}, Verbs: permission.ALL}}}
	require.NoError(t, couchdb.CreateDoc(inst, link))
	grant, err := permission.GetForShareCode(inst, "token")
	require.NoError(t, err)
	require.NoError(t, vfs.Allows(fs, grant.Permissions, permission.GET, moved))
	got, err := EnsureDocsFolder(inst)
	require.NoError(t, err)
	require.Equal(t, "/Docs", got.Fullpath)
	require.NotEqual(t, moved.ID(), got.ID())
	old, err := fs.DirByID(moved.ID())
	require.NoError(t, err)
	require.Equal(t, moved.Rev(), old.Rev())
	again, err = EnsureDocsFolder(inst)
	require.NoError(t, err)
	require.Equal(t, got.ID(), again.ID())
}

func TestDocsFolderUnavailable(t *testing.T) {
	inst := docsInstance(t, "Docs")
	dir, err := EnsureDocsFolder(inst)
	require.NoError(t, err)
	dir.DirID = "missing"
	require.NoError(t, couchdb.UpdateDoc(inst, dir))
	got, err := EnsureDocsFolder(inst)
	require.Error(t, err)
	require.Nil(t, got)
	var binding couchdb.JSONDoc
	require.NoError(t, couchdb.GetDoc(inst, consts.PointerFolders, "docs", &binding))
	require.Equal(t, dir.ID(), binding.M["directory_id"])
}

func TestDocsFolderRoot(t *testing.T) {
	inst := docsInstance(t, "Docs")
	old, err := EnsureDocsFolder(inst)
	require.NoError(t, err)
	link := &permission.Permission{Type: permission.TypeShareByLink, Codes: map[string]string{"email": "token"}, Permissions: permission.Set{{Type: consts.Files, Values: []string{consts.RootDirID}, Verbs: permission.ALL}}}
	require.NoError(t, couchdb.CreateDoc(inst, link))
	got, err := EnsureDocsFolder(inst)
	require.ErrorIs(t, err, errUnsafeFolder)
	require.Nil(t, got)
	_, err = inst.VFS().DirByPath("/Documents (1)")
	require.Error(t, err)
	link.ExpiresAt = "2020-01-01T00:00:00Z"
	require.NoError(t, couchdb.UpdateDoc(inst, link))
	got, err = EnsureDocsFolder(inst)
	require.NoError(t, err)
	require.Equal(t, "/Documents (1)", got.Fullpath)
	require.NotEqual(t, old.ID(), got.ID())
}

func TestDocsFolderPreflight(t *testing.T) {
	inst := docsInstance(t, "Docs")
	other := &sharing.Sharing{Owner: true, Active: true, Rules: []sharing.Rule{{DocType: consts.Files, Selector: "name", Values: []string{"Other"}}}}
	require.NoError(t, couchdb.CreateDoc(inst, other))
	link := &permission.Permission{Type: permission.TypeShareByLink, SourceID: consts.Apps + "/missing", Codes: map[string]string{"email": "token"}, Permissions: permission.Set{{Type: consts.Files, Selector: "name", Values: []string{"Documents"}, Verbs: permission.ALL}}}
	require.NoError(t, couchdb.CreateDoc(inst, link))
	mode := build.BuildMode
	t.Cleanup(func() { build.BuildMode = mode })
	build.BuildMode = build.ModeDev
	_, err := permission.GetForShareCode(inst, "token")
	require.NoError(t, err)
	candidate, err := EnsureDocsFolder(inst)
	require.NoError(t, err)
	require.Equal(t, "/Documents (1)", candidate.Fullpath)
	other.Rules = append(other.Rules, sharing.Rule{Local: true, DocType: consts.Files, Values: []string{candidate.ID()}})
	require.NoError(t, couchdb.UpdateDoc(inst, other))
	kept, err := EnsureDocsFolder(inst)
	require.NoError(t, err)
	require.Equal(t, candidate.ID(), kept.ID())
	link.Permissions[0].Values = []string{candidate.Name()}
	require.NoError(t, couchdb.UpdateDoc(inst, link))
	_, err = inst.VFS().DirByPath("/Documents")
	require.Error(t, err)
	build.BuildMode = build.ModeProd
	_, err = permission.GetForShareCode(inst, "token")
	require.ErrorIs(t, err, permission.ErrExpiredToken)
	dir, err := EnsureDocsFolder(inst)
	require.NoError(t, err)
	require.Equal(t, candidate.ID(), dir.ID())
	link.SourceID = ""
	link.Permissions[0].Selector = "_id"
	link.Permissions[0].Values = []string{dir.ID()}
	require.NoError(t, couchdb.UpdateDoc(inst, link))
	require.Error(t, vfs.Allows(inst.VFS(), link.Permissions, permission.GET, dir))
	again, err := EnsureDocsFolder(inst)
	require.NoError(t, err)
	require.Equal(t, dir.ID(), again.ID())
}

func TestDocsFolderInvalidDefault(t *testing.T) {
	inst := docsInstance(t, "../other")
	got, err := EnsureDocsFolder(inst)
	require.ErrorIs(t, err, errUnsafeFolder)
	require.Nil(t, got)
	_, err = inst.VFS().DirByPath("/Documents")
	require.Error(t, err)
}
