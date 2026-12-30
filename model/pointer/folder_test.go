package pointer

import (
	"io"
	"os"
	"testing"

	"github.com/cozy/cozy-stack/model/app"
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
		go func() { dir, err := EnsureFolder(inst, "docs"); results <- result{dir, err} }()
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
	again, err := EnsureFolder(inst, "docs")
	require.NoError(t, err)
	require.Equal(t, first.dir.ID(), again.ID())
	drive.Rules[0].Values = []string{again.ID()}
	require.NoError(t, couchdb.UpdateDoc(inst, drive))
	got, err := EnsureFolder(inst, "docs")
	require.NoError(t, err)
	require.NotEqual(t, again.ID(), got.ID())
	require.Equal(t, "/Docs", got.Fullpath)
	old, err := fs.DirByID(again.ID())
	require.NoError(t, err)
	require.Equal(t, again.Rev(), old.Rev())
}

func TestDocsFolderMalformedDrive(t *testing.T) {
	inst := docsInstance(t, "Docs")
	dir, err := EnsureFolder(inst, "docs")
	require.NoError(t, err)
	drive := &sharing.Sharing{Owner: true, Active: true, Drive: true}
	require.NoError(t, couchdb.CreateDoc(inst, drive))
	got, err := EnsureFolder(inst, "docs")
	require.ErrorIs(t, err, sharing.ErrMalformedDrive)
	require.Nil(t, got)
	drive.Rules = []sharing.Rule{{DocType: consts.Files, Values: []string{dir.ID()}}}
	require.NoError(t, couchdb.UpdateDoc(inst, drive))
	other := &sharing.Sharing{Owner: true, Active: true, Rules: []sharing.Rule{{DocType: consts.Files, Selector: "unknown", Values: []string{"other"}}}}
	require.NoError(t, couchdb.CreateDoc(inst, other))
	_, err = EnsureFolder(inst, "docs")
	require.ErrorIs(t, err, errUnsafeFolder)
	var binding couchdb.JSONDoc
	require.NoError(t, couchdb.GetDoc(inst, consts.PointerFolders, "docs", &binding))
	require.Equal(t, "", binding.M["directory_id"])
}

func TestDocsFolderLink(t *testing.T) {
	inst := docsInstance(t, "Docs")
	mode := build.BuildMode
	t.Cleanup(func() { build.BuildMode = mode })
	build.BuildMode = build.ModeProd
	inst.Locale = "nl"
	dir, err := EnsureFolder(inst, "docs")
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
	again, err := EnsureFolder(inst, "docs")
	require.NoError(t, err)
	require.Equal(t, dir.ID(), again.ID())
	require.Equal(t, "/Private/Personal", again.Fullpath)
	link := &permission.Permission{Type: permission.TypeShareByLink, SourceID: consts.Apps + "/docs", Codes: map[string]string{"email": "token", "other": "other-token"}, Permissions: permission.Set{{Type: "io.cozy.*", Selector: "referenced_by", Values: []string{"example"}, Verbs: permission.ALL}}}
	require.NoError(t, couchdb.CreateDoc(inst, link))
	grant, err := permission.GetForShareCode(inst, "token")
	require.NoError(t, err)
	require.NoError(t, vfs.Allows(fs, grant.Permissions, permission.GET, moved))
	got, err := EnsureFolder(inst, "docs")
	require.NoError(t, err)
	require.Equal(t, "/Docs", got.Fullpath)
	require.NotEqual(t, moved.ID(), got.ID())
	old, err := fs.DirByID(moved.ID())
	require.NoError(t, err)
	require.Equal(t, moved.Rev(), old.Rev())
	again, err = EnsureFolder(inst, "docs")
	require.NoError(t, err)
	require.Equal(t, got.ID(), again.ID())
}

func TestDocsFolderReplacesMissingOrTrashed(t *testing.T) {
	for _, state := range []string{"missing", "deleted", "trashed", "trashed-parent"} {
		t.Run(state, func(t *testing.T) {
			inst := docsInstance(t, "Docs")
			fs := inst.VFS()
			old, err := EnsureFolder(inst, "docs")
			require.NoError(t, err)
			id := old.ID()
			switch state {
			case "missing":
				id = "missing"
				var binding couchdb.JSONDoc
				require.NoError(t, couchdb.GetDoc(inst, consts.PointerFolders, "docs", &binding))
				binding.Type = consts.PointerFolders
				binding.M["directory_id"] = id
				require.NoError(t, couchdb.UpdateDoc(inst, &binding))
			case "deleted", "trashed":
				old, err = vfs.TrashDir(fs, old)
				require.NoError(t, err)
				if state == "deleted" {
					require.NoError(t, fs.DestroyDirAndContent(old, fs.EnsureErased))
				}
			case "trashed-parent":
				parent, err := vfs.Mkdir(fs, "/Parent", nil)
				require.NoError(t, err)
				parentID := parent.ID()
				old, err = vfs.ModifyDirMetadata(fs, old, &vfs.DocPatch{DirID: &parentID})
				require.NoError(t, err)
				_, err = vfs.TrashDir(fs, parent)
				require.NoError(t, err)
				old, err = fs.DirByID(id)
				require.NoError(t, err)
				require.True(t, vfs.IsInTrash(old.Fullpath))
			}
			got, err := EnsureFolder(inst, "docs")
			require.NoError(t, err)
			require.NotEqual(t, old.ID(), got.ID())
			require.Equal(t, []couchdb.DocReference{{Type: consts.Apps, ID: consts.Apps + "/docs"}}, got.ReferencedBy,
				"the reference shows the folder of the app in Drive")
			again, err := EnsureFolder(inst, "docs")
			require.NoError(t, err)
			require.Equal(t, got.ID(), again.ID())
			var stored vfs.DirDoc
			err = couchdb.GetDoc(inst, consts.Files, id, &stored)
			switch state {
			case "missing":
				require.True(t, couchdb.IsNotFoundError(err), "%v", err)
				stored, err := fs.DirByID(old.ID())
				require.NoError(t, err)
				require.Equal(t, old.Rev(), stored.Rev())
				require.Equal(t, "/Documents (1)", got.Fullpath)
			case "deleted":
				require.True(t, couchdb.IsDeletedError(err), "%v", err)
				require.Equal(t, "/Documents", got.Fullpath)
			default:
				require.NoError(t, err)
				require.Equal(t, old.Rev(), stored.Rev())
				require.Equal(t, old.Fullpath, stored.Fullpath)
				require.Equal(t, "/Documents", got.Fullpath)
			}
		})
	}
}

func TestDocsFolderReplacesBindingUnderReservedFolders(t *testing.T) {
	for _, reservedID := range []string{consts.SharedWithMeDirID, consts.NoLongerSharedDirID} {
		t.Run(reservedID, func(t *testing.T) {
			inst := docsInstance(t, "Docs")
			fs := inst.VFS()
			old, err := EnsureFolder(inst, "docs")
			require.NoError(t, err)

			// No longer shared can also be at the root, independently of Shared with me.
			reserved, err := vfs.NewDirDocWithPath("Received", consts.RootDirID, "/", nil)
			require.NoError(t, err)
			reserved.DocID = reservedID
			require.NoError(t, fs.CreateDir(reserved))
			parent, err := vfs.Mkdir(fs, "/Received/Parent", nil)
			require.NoError(t, err)
			parentID := parent.ID()
			moved, err := vfs.ModifyDirMetadata(fs, old, &vfs.DocPatch{DirID: &parentID})
			require.NoError(t, err)
			file, err := vfs.Create(fs, moved.Fullpath+"/keep.txt")
			require.NoError(t, err)
			_, err = io.WriteString(file, "Keep this content")
			require.NoError(t, err)
			require.NoError(t, file.Close())
			storedFile, err := fs.FileByPath(moved.Fullpath + "/keep.txt")
			require.NoError(t, err)

			got, err := EnsureFolder(inst, "docs")
			require.NoError(t, err)
			require.NotEqual(t, old.ID(), got.ID())
			require.Equal(t, "/Documents", got.Fullpath)
			again, err := EnsureFolder(inst, "docs")
			require.NoError(t, err)
			require.Equal(t, got.ID(), again.ID())

			var binding couchdb.JSONDoc
			require.NoError(t, couchdb.GetDoc(inst, consts.PointerFolders, "docs", &binding))
			require.Equal(t, got.ID(), binding.M["directory_id"])
			storedDir, err := fs.DirByID(moved.ID())
			require.NoError(t, err)
			require.Equal(t, moved.Rev(), storedDir.Rev())
			require.Equal(t, moved.Fullpath, storedDir.Fullpath)
			kept, err := fs.FileByPath(moved.Fullpath + "/keep.txt")
			require.NoError(t, err)
			require.Equal(t, storedFile.ID(), kept.ID())
			require.Equal(t, storedFile.Rev(), kept.Rev())
			content, err := fs.OpenFile(kept)
			require.NoError(t, err)
			defer content.Close()
			data, err := io.ReadAll(content)
			require.NoError(t, err)
			require.Equal(t, "Keep this content", string(data))
		})
	}
}

func TestDocsFolderKeepsBindingWhenReservedAncestryIsUnreadable(t *testing.T) {
	inst := docsInstance(t, "Docs")
	old, err := EnsureFolder(inst, "docs")
	require.NoError(t, err)
	reserved, err := sharing.EnsureSharedWithMeDir(inst)
	require.NoError(t, err)
	reservedID := reserved.ID()
	fs := inst.VFS()
	_, err = vfs.ModifyDirMetadata(fs, old, &vfs.DocPatch{DirID: &reservedID})
	require.NoError(t, err)
	// Model a missing parent without moving or deleting any VFS data.
	reserved.DirID = "missing"
	require.NoError(t, couchdb.UpdateDoc(inst, reserved))
	var before couchdb.JSONDoc
	require.NoError(t, couchdb.GetDoc(inst, consts.PointerFolders, "docs", &before))

	got, err := EnsureFolder(inst, "docs")
	require.True(t, couchdb.IsNotFoundError(err), "%v", err)
	require.Nil(t, got)
	var after couchdb.JSONDoc
	require.NoError(t, couchdb.GetDoc(inst, consts.PointerFolders, "docs", &after))
	require.Equal(t, before.Rev(), after.Rev())
	require.Equal(t, old.ID(), after.M["directory_id"])
	_, err = fs.DirByPath("/Documents")
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestDocsFolderWrongBindingType(t *testing.T) {
	inst := docsInstance(t, "Docs")
	fs := inst.VFS()
	f, err := vfs.Create(fs, "/Existing")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	file, err := fs.FileByPath("/Existing")
	require.NoError(t, err)
	binding := &couchdb.JSONDoc{Type: consts.PointerFolders, M: map[string]interface{}{
		"_id": "docs", "directory_id": file.ID(),
	}}
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, binding))
	got, err := EnsureFolder(inst, "docs")
	require.ErrorIs(t, err, errUnsafeFolder)
	require.Nil(t, got)
	var stored couchdb.JSONDoc
	require.NoError(t, couchdb.GetDoc(inst, consts.PointerFolders, "docs", &stored))
	require.Equal(t, binding.Rev(), stored.Rev())
}

func TestDocsFolderUnavailable(t *testing.T) {
	inst := docsInstance(t, "Docs")
	dir, err := EnsureFolder(inst, "docs")
	require.NoError(t, err)
	dir.DirID = "missing"
	require.NoError(t, couchdb.UpdateDoc(inst, dir))
	got, err := EnsureFolder(inst, "docs")
	require.Error(t, err)
	require.Nil(t, got)
	var binding couchdb.JSONDoc
	require.NoError(t, couchdb.GetDoc(inst, consts.PointerFolders, "docs", &binding))
	require.Equal(t, dir.ID(), binding.M["directory_id"])
}

func TestDocsFolderRoot(t *testing.T) {
	inst := docsInstance(t, "Docs")
	old, err := EnsureFolder(inst, "docs")
	require.NoError(t, err)
	link := &permission.Permission{Type: permission.TypeShareByLink, Codes: map[string]string{"email": "token"}, Permissions: permission.Set{{Type: consts.Files, Values: []string{consts.RootDirID}, Verbs: permission.ALL}}}
	require.NoError(t, couchdb.CreateDoc(inst, link))
	got, err := EnsureFolder(inst, "docs")
	require.ErrorIs(t, err, errUnsafeFolder)
	require.Nil(t, got)
	_, err = inst.VFS().DirByPath("/Documents (1)")
	require.Error(t, err)
	link.ExpiresAt = "2020-01-01T00:00:00Z"
	require.NoError(t, couchdb.UpdateDoc(inst, link))
	got, err = EnsureFolder(inst, "docs")
	require.NoError(t, err)
	require.Equal(t, "/Documents (1)", got.Fullpath)
	require.NotEqual(t, old.ID(), got.ID())
}

func TestDocsFolderPreflight(t *testing.T) {
	for _, source := range []string{consts.Apps, consts.Konnectors} {
		t.Run(source, func(t *testing.T) {
			inst := docsInstance(t, "Docs")
			mode := build.BuildMode
			t.Cleanup(func() { build.BuildMode = mode })
			build.BuildMode = build.ModeProd
			other := &sharing.Sharing{Owner: true, Active: true, Rules: []sharing.Rule{{DocType: consts.Files, Selector: "name", Values: []string{"Other"}}}}
			require.NoError(t, couchdb.CreateDoc(inst, other))
			link := &permission.Permission{Type: permission.TypeShareByLink, SourceID: source + "/missing", Codes: map[string]string{"email": "token"}, Permissions: permission.Set{{Type: consts.Files, Selector: "name", Values: []string{"Documents"}, Verbs: permission.ALL}}}
			require.NoError(t, couchdb.CreateDoc(inst, link))
			_, err := permission.GetForShareCode(inst, "token")
			require.ErrorIs(t, err, permission.ErrExpiredToken)
			candidate, err := EnsureFolder(inst, "docs")
			require.NoError(t, err)
			require.Equal(t, "/Documents (1)", candidate.Fullpath)
			other.Rules = append(other.Rules, sharing.Rule{Local: true, DocType: consts.Files, Values: []string{candidate.ID()}})
			require.NoError(t, couchdb.UpdateDoc(inst, other))
			kept, err := EnsureFolder(inst, "docs")
			require.NoError(t, err)
			require.Equal(t, candidate.ID(), kept.ID())
			link.Permissions[0].Values = []string{candidate.Name()}
			require.NoError(t, couchdb.UpdateDoc(inst, link))
			dir, err := EnsureFolder(inst, "docs")
			require.NoError(t, err)
			require.NotEqual(t, candidate.ID(), dir.ID())
			require.Equal(t, "/Documents", dir.Fullpath)
			link.Permissions[0].Selector = "_id"
			link.Permissions[0].Values = []string{dir.ID()}
			require.NoError(t, couchdb.UpdateDoc(inst, link))
			require.Error(t, vfs.Allows(inst.VFS(), link.Permissions, permission.GET, dir))
			again, err := EnsureFolder(inst, "docs")
			require.NoError(t, err)
			require.Equal(t, dir.ID(), again.ID())
		})
	}
}

func TestDocsFolderSharingSources(t *testing.T) {
	inst := docsInstance(t, "Docs")
	mode := build.BuildMode
	t.Cleanup(func() { build.BuildMode = mode })
	build.BuildMode = build.ModeProd
	gone, present := &sharing.Sharing{}, &sharing.Sharing{}
	for _, source := range []*sharing.Sharing{gone, present} {
		require.NoError(t, couchdb.CreateDoc(inst, source))
		link := &permission.Permission{
			Type: permission.TypeShareByLink, SourceID: consts.Sharings + "/" + source.ID(),
			Codes:       map[string]string{"email": source.ID()},
			Permissions: permission.Set{{Type: consts.Files, Selector: "name", Values: []string{"Documents"}, Verbs: permission.ALL}},
		}
		require.NoError(t, couchdb.CreateDoc(inst, link))
	}
	require.NoError(t, couchdb.DeleteDoc(inst, gone))
	candidate, err := EnsureFolder(inst, "docs")
	require.NoError(t, err)
	require.Equal(t, "/Documents (1)", candidate.Fullpath)
	require.NoError(t, couchdb.DeleteDoc(inst, present))
	_, err = vfs.TrashDir(inst.VFS(), candidate)
	require.NoError(t, err)
	got, err := EnsureFolder(inst, "docs")
	require.NoError(t, err)
	require.Equal(t, "/Documents", got.Fullpath)
}

func TestDocsFolderSharedAncestor(t *testing.T) {
	for _, tc := range []struct {
		name, selector        string
		active, drive, reject bool
	}{
		{name: "active-by-id", active: true},
		{name: "active-by-reference", selector: couchdb.SelectorReferencedBy, active: true},
		{name: "active-by-name", selector: "name", active: true},
		{name: "inactive", selector: "name"},
		{name: "unknown-selector", selector: "metadata.unknown", active: true, reject: true},
		{name: "drive-root-id-despite-selector", selector: "name", active: true, drive: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := docsInstance(t, "Docs")
			dir, err := EnsureFolder(inst, "docs")
			require.NoError(t, err)
			fs := inst.VFS()
			parent, err := vfs.Mkdir(fs, "/Parent", nil)
			require.NoError(t, err)
			ref := couchdb.DocReference{Type: "io.cozy.foos", ID: "example"}
			parent.AddReferencedBy(ref)
			require.NoError(t, couchdb.UpdateDoc(inst, parent))
			parentID := parent.ID()
			moved, err := vfs.ModifyDirMetadata(fs, dir, &vfs.DocPatch{DirID: &parentID})
			require.NoError(t, err)
			value := parentID
			if tc.selector == couchdb.SelectorReferencedBy {
				value = ref.Type + "/" + ref.ID
			} else if tc.selector == "name" && !tc.drive {
				value = parent.Name()
			}
			s := &sharing.Sharing{Owner: true, Active: tc.active, Drive: tc.drive, Rules: []sharing.Rule{{DocType: consts.Files, Selector: tc.selector, Values: []string{value}}}}
			require.NoError(t, couchdb.CreateDoc(inst, s))
			got, err := EnsureFolder(inst, "docs")
			switch {
			case tc.reject:
				require.ErrorIs(t, err, errUnsafeFolder)
				require.Nil(t, got)
			case !tc.active:
				require.NoError(t, err)
				require.Equal(t, moved.ID(), got.ID())
			default:
				require.NoError(t, err)
				require.NotEqual(t, moved.ID(), got.ID())
				require.Equal(t, "/Documents", got.Fullpath)
			}
			unchanged, err := fs.DirByID(moved.ID())
			require.NoError(t, err)
			require.Equal(t, moved.Rev(), unchanged.Rev())
			unchanged, err = fs.DirByID(parentID)
			require.NoError(t, err)
			require.Equal(t, parent.Rev(), unchanged.Rev())
		})
	}
}

func TestDocsFolderManifest(t *testing.T) {
	for _, tc := range []struct {
		name string
		want error
	}{
		{name: "absent", want: app.ErrNotFound},
		{name: "not-ready", want: app.ErrBadState},
		{name: "no-magic-folder", want: errUnsafeFolder},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := docsInstance(t, "Docs")
			manifest := couchdb.JSONDoc{Type: consts.Apps}
			require.NoError(t, couchdb.GetDoc(inst, consts.Apps, consts.Apps+"/docs", &manifest))
			switch tc.name {
			case "absent":
				require.NoError(t, couchdb.DeleteDoc(inst, &manifest))
			case "not-ready":
				manifest.M["state"] = app.Installing
				require.NoError(t, couchdb.UpdateDoc(inst, &manifest))
			case "no-magic-folder":
				delete(manifest.M, "magic_folder")
				require.NoError(t, couchdb.UpdateDoc(inst, &manifest))
			}
			got, err := EnsureFolder(inst, "docs")
			require.ErrorIs(t, err, tc.want)
			require.Nil(t, got)
			_, err = inst.VFS().DirByPath("/Documents")
			require.Error(t, err)
			var binding couchdb.JSONDoc
			err = couchdb.GetDoc(inst, consts.PointerFolders, "docs", &binding)
			require.True(t, couchdb.IsNotFoundError(err), "%v", err)
		})
	}
}

func TestDocsFolderInvalidDefault(t *testing.T) {
	inst := docsInstance(t, "../other")
	got, err := EnsureFolder(inst, "docs")
	require.ErrorIs(t, err, errUnsafeFolder)
	require.Nil(t, got)
	_, err = inst.VFS().DirByPath("/Documents")
	require.Error(t, err)
}

func TestFolderPerApp(t *testing.T) {
	inst := docsInstance(t, "Docs")
	grist := &couchdb.JSONDoc{Type: consts.Apps, M: map[string]interface{}{
		"_id": consts.Apps + "/grist", "slug": "grist", "state": "ready", "magic_folder": "Grist",
	}}
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, grist))

	docs, err := EnsureFolder(inst, "docs")
	require.NoError(t, err)
	require.Equal(t, "/Documents", docs.Fullpath)
	sheets, err := EnsureFolder(inst, "grist")
	require.NoError(t, err)
	require.Equal(t, "/Grist", sheets.Fullpath)

	for slug, dir := range map[string]*vfs.DirDoc{"docs": docs, "grist": sheets} {
		binding := couchdb.JSONDoc{}
		require.NoError(t, couchdb.GetDoc(inst, consts.PointerFolders, slug, &binding))
		require.Equal(t, dir.ID(), binding.M["directory_id"])
	}
}
