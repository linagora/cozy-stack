package sharing

import (
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDriveURLHelpers(t *testing.T) {
	config.UseTestFile(t)
	inst := &instance.Instance{Domain: "alice.example.net"}

	t.Run("DirectoryRootTarget", func(t *testing.T) {
		s := &Sharing{
			SID:   "sharing-id",
			Drive: true,
			Rules: []Rule{{DocType: consts.Files, Values: []string{"folder-id"}}},
		}

		u := s.DriveTargetURL(inst)
		assert.Empty(t, u.RawQuery)
		assert.Equal(t, "/shareddrive/sharing-id/folder-id", u.Fragment)
	})

	t.Run("FileRootTarget", func(t *testing.T) {
		s := &Sharing{
			SID:           "sharing-id",
			Drive:         true,
			DriveRootType: DriveRootTypeFile,
			Rules:         []Rule{{DocType: consts.Files, Values: []string{"file-id"}}},
		}

		u := s.DriveTargetURL(inst)
		assert.Empty(t, u.RawQuery)
		assert.Equal(t, "/sharings/shareddrive/sharing-id/file/file-id", u.Fragment)
	})

	t.Run("FallbackTarget", func(t *testing.T) {
		s := &Sharing{
			SID:   "sharing-id",
			Drive: true,
		}

		u := s.DriveTargetURL(inst)
		assert.Empty(t, u.RawQuery)
		assert.Equal(t, "/sharings", u.Fragment)
	})

	t.Run("AuthorizeSharingURL", func(t *testing.T) {
		s := &Sharing{SID: "sharing-id"}
		u, err := url.Parse(s.AuthorizeSharingURL(inst, "state-id"))
		require.NoError(t, err)

		assert.Equal(t, "/auth/authorize/sharing", u.Path)
		assert.Equal(t, "sharing-id", u.Query().Get("sharing_id"))
		assert.Equal(t, "state-id", u.Query().Get("state"))
	})

	t.Run("DriveShortcutURL", func(t *testing.T) {
		s := &Sharing{
			SID:         "sharing-id",
			Drive:       true,
			Credentials: []Credentials{{State: "state-id"}},
			Rules:       []Rule{{DocType: consts.Files, Values: []string{"folder-id"}}},
		}

		pendingURL, err := url.Parse(s.driveShortcutURL(inst, false))
		require.NoError(t, err)
		assert.Equal(t, "/auth/authorize/sharing", pendingURL.Path)
		assert.Equal(t, "sharing-id", pendingURL.Query().Get("sharing_id"))
		assert.Equal(t, "state-id", pendingURL.Query().Get("state"))

		seenURL, err := url.Parse(s.driveShortcutURL(inst, true))
		require.NoError(t, err)
		assert.Empty(t, seenURL.RawQuery)
		assert.Equal(t, "/shareddrive/sharing-id/folder-id", seenURL.Fragment)
	})
}

func TestNonNilFileDocs(t *testing.T) {
	noteFile := &vfs.FileDoc{
		DocID: "note-file",
		Mime:  consts.NoteMimeType,
	}
	textFile := &vfs.FileDoc{
		DocID: "text-file",
		Mime:  "text/plain",
	}

	docs := nonNilFileDocs([]*vfs.FileDoc{nil, noteFile, textFile})

	assert.Equal(t, []*vfs.FileDoc{noteFile, textFile}, docs)
}

func TestFiles(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()

	t.Run("MakeXorKey", func(t *testing.T) {
		key := MakeXorKey()
		assert.Len(t, key, 16)
		for _, k := range key {
			assert.True(t, k < 16)
		}
	})

	t.Run("XorID", func(t *testing.T) {
		id := "12345678-abcd-90ef-1337-cafebee54321"
		assert.Equal(t, id, XorID(id, []byte{0}))
		assert.Equal(t, id, XorID(id, []byte{0, 0, 0, 0}))

		key := MakeXorKey()
		xored := XorID(id, key)
		assert.NotEqual(t, id, xored)
		assert.Equal(t, id, XorID(xored, key))
		for _, c := range xored {
			switch {
			case '0' <= c && c <= '9':
			case 'a' <= c && c <= 'f':
			default:
				assert.Equal(t, '-', c)
			}
		}

		expected := "03254769-badc-81fe-0226-dbefaff45230"
		assert.Equal(t, expected, XorID(id, []byte{1}))

		expected = "133b5777-bb3d-9fee-e327-cbf1bfea422e"
		assert.Equal(t, expected, XorID(id, []byte{0, 1, 0, 15}))
	})

	t.Run("SortFilesToSent", func(t *testing.T) {
		s := &Sharing{}
		foo := map[string]interface{}{"type": "directory", "name": "foo", "path": "/foo"}
		foobar := map[string]interface{}{"type": "directory", "name": "bar", "path": "/foo/bar"}
		foobarbaz := map[string]interface{}{"type": "directory", "name": "baz", "path": "/foo/bar/baz"}
		dela := map[string]interface{}{"_deleted": true, "_id": "dela"} // No type, name, or path on deleted docs
		delb := map[string]interface{}{"_deleted": true, "_id": "delb"}
		filea := map[string]interface{}{"type": "file", "name": "filea"}
		fileb := map[string]interface{}{"type": "file", "name": "fileb"}
		filec := map[string]interface{}{"type": "file", "name": "filec"}
		files := []map[string]interface{}{filea, foobar, foobarbaz, dela, delb, fileb, filec, foo}
		s.SortFilesToSent(files)
		expected := []map[string]interface{}{foo, foobar, foobarbaz, filea, fileb, filec, dela, delb}
		assert.Equal(t, expected, files)
	})

	t.Run("DriveRootTypeDefaults", func(t *testing.T) {
		s := &Sharing{Drive: true}
		assert.Equal(t, DriveRootTypeDirectory, s.NormalizedDriveRootType())
		assert.True(t, s.HasDirectoryDriveRoot())
		assert.False(t, s.HasFileDriveRoot())
	})

	t.Run("DriveRootTypeHelpers", func(t *testing.T) {
		fileDrive := &Sharing{Drive: true, DriveRootType: DriveRootTypeFile}
		assert.Equal(t, DriveRootTypeFile, fileDrive.NormalizedDriveRootType())
		assert.True(t, fileDrive.HasFileDriveRoot())
		assert.False(t, fileDrive.HasDirectoryDriveRoot())

		assert.True(t, IsValidDriveRootType(""))
		assert.True(t, IsValidDriveRootType(DriveRootTypeDirectory))
		assert.True(t, IsValidDriveRootType(DriveRootTypeFile))
		assert.False(t, IsValidDriveRootType("album"))
	})

	t.Run("CreateFileRootDriveShortcutMetadata", func(t *testing.T) {
		s := Sharing{
			SID:           uuidv7(),
			Drive:         true,
			DriveRootType: DriveRootTypeFile,
			Rules: []Rule{
				{
					Title:   "report.txt",
					DocType: consts.Files,
					Mime:    "text/plain",
					Values:  []string{uuidv7()},
				},
			},
			Members: []Member{
				{Instance: "https://owner.example.net/"},
			},
		}

		err := s.CreateDriveShortcut(inst, true)
		require.NoError(t, err)
		require.NotEmpty(t, s.ShortcutID)

		shortcut, err := inst.VFS().FileByID(s.ShortcutID)
		require.NoError(t, err)
		assert.Equal(t, consts.RootDirID, shortcut.DirID)
		target, ok := shortcut.Metadata["target"].(map[string]interface{})
		require.True(t, ok)
		assert.Equal(t, consts.Files, target["_type"])
		assert.Equal(t, DriveRootTypeFile, target["drive_root_type"])
		assert.Equal(t, "text/plain", target["mime"])
		assert.Equal(t, "text", target["class"])

		legacyDir, err := vfs.NewDirDocWithPath("Old drives", consts.RootDirID, "/", nil)
		require.NoError(t, err)
		legacyDir.DocID = consts.SharedDrivesDirID
		require.NoError(t, inst.VFS().CreateDir(legacyDir))
		_, err = vfs.ModifyFileMetadata(inst.VFS(), shortcut, &vfs.DocPatch{DirID: &legacyDir.DocID})
		require.NoError(t, err)
		require.NoError(t, s.CreateDriveShortcut(inst, true))
		updated, err := inst.VFS().FileByID(s.ShortcutID)
		require.NoError(t, err)
		assert.Equal(t, shortcut.DocID, updated.DocID)
		assert.Equal(t, legacyDir.DocID, updated.DirID)
	})

	t.Run("CreateDriveShortcutKeepsShortcutIDOnConflict", func(t *testing.T) {
		stale := Sharing{
			Drive: true,
			Rules: []Rule{
				{
					Title:   "Conflicting drive",
					DocType: consts.Files,
					Values:  []string{uuidv7()},
				},
			},
			Members: []Member{
				{Instance: "https://owner.example.net/"},
			},
		}
		require.NoError(t, couchdb.CreateDoc(inst, &stale))

		accepted, err := FindSharing(inst, stale.SID)
		require.NoError(t, err)
		accepted.Active = true
		require.NoError(t, couchdb.UpdateDoc(inst, accepted))

		require.NoError(t, stale.CreateDriveShortcut(inst, true))
		require.NotEmpty(t, stale.ShortcutID)

		saved, err := FindSharing(inst, stale.SID)
		require.NoError(t, err)
		assert.Equal(t, stale.ShortcutID, saved.ShortcutID)
		assert.True(t, saved.Active)
	})

	t.Run("CreateDriveShortcutKeepsExtensionOnNameConflict", func(t *testing.T) {
		for _, expected := range []string{
			"Same name drive.url",
			"Same name drive (2).url",
			"Same name drive (3).url",
		} {
			s := Sharing{
				SID:   uuidv7(),
				Drive: true,
				Rules: []Rule{
					{
						Title:   "Same name drive",
						DocType: consts.Files,
						Values:  []string{uuidv7()},
					},
				},
				Members: []Member{
					{Instance: "https://owner.example.net/"},
				},
			}
			require.NoError(t, s.CreateDriveShortcut(inst, true))

			shortcut, err := inst.VFS().FileByID(s.ShortcutID)
			require.NoError(t, err)
			assert.Equal(t, expected, shortcut.DocName)
			assert.Equal(t, consts.RootDirID, shortcut.DirID)
			assert.Equal(t, consts.ShortcutMimeType, shortcut.Mime)
		}
	})

	t.Run("CreateShortcutKeepsExtensionOnNameConflict", func(t *testing.T) {
		sharedWithMe, err := EnsureSharedWithMeDir(inst)
		require.NoError(t, err)

		for _, expected := range []string{
			"Same name sharing.url",
			"Same name sharing (2).url",
		} {
			s := Sharing{
				SID:         uuidv7(),
				Description: "Same name sharing",
				Rules: []Rule{
					{
						Title:   "Same name sharing",
						DocType: consts.Files,
						Values:  []string{uuidv7()},
					},
				},
				Members: []Member{
					{Instance: "https://owner.example.net/"},
				},
			}
			require.NoError(t, s.CreateShortcut(inst, "https://owner.example.net/preview", true))

			shortcut, err := inst.VFS().FileByID(s.ShortcutID)
			require.NoError(t, err)
			assert.Equal(t, expected, shortcut.DocName)
			assert.Equal(t, sharedWithMe.DocID, shortcut.DirID)
			assert.Equal(t, consts.ShortcutMimeType, shortcut.Mime)
		}
	})

	t.Run("SharingDir", func(t *testing.T) {
		s := Sharing{
			SID: uuidv7(),
			Rules: []Rule{
				{
					Title:   "Test sharing dir",
					DocType: consts.Files,
					Values:  []string{uuidv7()},
				},
			},
		}
		d1, err := s.CreateDirForSharing(inst, &s.Rules[0], "")
		assert.NoError(t, err)

		d2, err := s.GetSharingDir(inst)
		assert.NoError(t, err)
		if assert.NotNil(t, d2) {
			assert.Equal(t, d1.DocID, d2.DocID)
			assert.Equal(t, "Test sharing dir", d2.DocName)
			assert.Equal(t, "/Tree Shared with me/Test sharing dir", d2.Fullpath)
			assert.Len(t, d2.ReferencedBy, 1)
			assert.Equal(t, consts.Sharings, d2.ReferencedBy[0].Type)
			assert.Equal(t, s.SID, d2.ReferencedBy[0].ID)
		}

		err = s.RemoveSharingDir(inst)
		assert.NoError(t, err)

		key := []string{consts.Sharings, s.SID}
		end := []string{key[0], key[1], couchdb.MaxString}
		req := &couchdb.ViewRequest{
			StartKey:    key,
			EndKey:      end,
			IncludeDocs: true,
		}
		var res couchdb.ViewResponse
		err = couchdb.ExecView(inst, couchdb.FilesReferencedByView, req, &res)
		assert.NoError(t, err)
		assert.Len(t, res.Rows, 0)
	})

	t.Run("CreateDir", func(t *testing.T) {
		s := Sharing{
			SID: uuidv7(),
			Rules: []Rule{
				{
					Title:   "Test create dir",
					DocType: consts.Files,
					Values:  []string{uuidv7()},
				},
			},
		}

		idFoo := uuidv7()
		target := map[string]interface{}{
			"_id":  idFoo,
			"_rev": "1-6b501ca58928b02b90c430fd730e8b17",
			"_revisions": map[string]interface{}{
				"start": float64(1),
				"ids": []interface{}{
					"6b501ca58928b02b90c430fd730e8b17",
				},
			},
			"name": "Foo",
		}
		assert.NoError(t, s.CreateDir(inst, target, resolveResolution))
		dir, err := inst.VFS().DirByID(idFoo)
		assert.NoError(t, err)
		if assert.NotNil(t, dir) {
			assert.Equal(t, idFoo, dir.DocID)
			assert.Equal(t, target["_rev"], dir.DocRev)
			assert.Equal(t, "Foo", dir.DocName)
			assert.Equal(t, "/Tree Shared with me/Test create dir/Foo", dir.Fullpath)
		}

		idBar := uuidv7()
		target = map[string]interface{}{
			"_id":  idBar,
			"_rev": "4-2ee767305024673cfb3f5af037cd2729",
			"_revisions": map[string]interface{}{
				"start": float64(4),
				"ids": []interface{}{
					"2ee767305024673cfb3f5af037cd2729",
					"753875d51501a6b1883a9d62b4d33f91",
				},
			},
			"dir_id":     idFoo,
			"name":       "Bar",
			"created_at": "2018-04-13T15:06:00.012345678+01:00",
			"updated_at": "2018-04-13T15:08:32.581420274+01:00",
			"tags":       []interface{}{"qux", "courge"},
		}
		assert.NoError(t, s.CreateDir(inst, target, resolveResolution))
		dir, err = inst.VFS().DirByID(idBar)
		assert.NoError(t, err)
		if assert.NotNil(t, dir) {
			assert.Equal(t, idBar, dir.DocID)
			assert.Equal(t, target["_rev"], dir.DocRev)
			assert.Equal(t, "Bar", dir.DocName)
			assert.Equal(t, "/Tree Shared with me/Test create dir/Foo/Bar", dir.Fullpath)
			assert.Equal(t, "2018-04-13 15:06:00.012345678 +0100 +0100", dir.CreatedAt.String())
			assert.Equal(t, "2018-04-13 15:08:32.581420274 +0100 +0100", dir.UpdatedAt.String())
			assert.Equal(t, []string{"qux", "courge"}, dir.Tags)
		}
	})

	t.Run("UpdateDir", func(t *testing.T) {
		s := Sharing{
			SID: uuidv7(),
			Rules: []Rule{
				{
					Title:   "Test update dir",
					DocType: consts.Files,
					Values:  []string{uuidv7()},
				},
			},
		}

		idFoo := uuidv7()
		target := map[string]interface{}{
			"_id":  idFoo,
			"_rev": "1-4fff5291a41bf1f493460d2070694c5a",
			"_revisions": map[string]interface{}{
				"start": float64(1),
				"ids": []interface{}{
					"4fff5291a41bf1f493460d2070694c5a",
				},
			},
			"name":       "Foo",
			"created_at": "2018-04-13T15:06:00.012345678+01:00",
			"updated_at": "2018-04-13T15:08:32.581420274+01:00",
			"tags":       []interface{}{"qux", "courge"},
		}
		assert.NoError(t, s.CreateDir(inst, target, resolveResolution))
		dir, err := inst.VFS().DirByID(idFoo)
		assert.NoError(t, err)
		if assert.NotNil(t, dir) {
			assert.Equal(t, idFoo, dir.DocID)
			assert.Equal(t, target["_rev"], dir.DocRev)
			assert.Equal(t, "Foo", dir.DocName)
			assert.Equal(t, "/Tree Shared with me/Test update dir/Foo", dir.Fullpath)
		}

		// Exclude dir from synchronization on a Desktop client
		dir.NotSynchronizedOn = append(dir.NotSynchronizedOn,
			couchdb.DocReference{ID: "ea24f891a41bf1f433460d20706d22c9", Type: "io.cozy.oauth.clients"},
		)
		err = couchdb.UpdateDoc(inst, dir)
		require.NoError(t, err)
		newTargetRev := strings.SplitN(dir.Rev(), "-", 2)[1]

		target = map[string]interface{}{
			"_id":  idFoo,
			"_rev": "3-96c72d35f3ad802484a61df501b0f1bb",
			"_revisions": map[string]interface{}{
				"start": float64(3),
				"ids": []interface{}{
					"96c72d35f3ad802484a61df501b0f1bb",
					newTargetRev,
					"4fff5291a41bf1f493460d2070694c5a",
				},
			},
			"name":       "Foo",
			"created_at": "2018-04-13T15:06:00.012345678+01:00",
			"updated_at": "2018-04-13T15:10:57.364765745+01:00",
			"tags":       []interface{}{"quux", "courge"},
		}
		var ref SharedRef
		err = couchdb.GetDoc(inst, consts.Shared, consts.Files+"/"+idFoo, &ref)
		assert.NoError(t, err)
		assert.NoError(t, s.UpdateDir(inst, target, dir, &ref, resolveResolution))
		dir, err = inst.VFS().DirByID(idFoo)
		assert.NoError(t, err)
		if assert.NotNil(t, dir) {
			assert.Equal(t, idFoo, dir.DocID)
			assert.Equal(t, target["_rev"], dir.DocRev)
			assert.Equal(t, "Foo", dir.DocName)
			assert.Equal(t, "/Tree Shared with me/Test update dir/Foo", dir.Fullpath)
			assert.Equal(t, "2018-04-13 15:06:00.012345678 +0100 +0100", dir.CreatedAt.String())
			assert.Equal(t, "2018-04-13 15:10:57.364765745 +0100 +0100", dir.UpdatedAt.String())
			assert.Equal(t, []string{"quux", "courge"}, dir.Tags)
			assert.Equal(t, []couchdb.DocReference{{ID: "ea24f891a41bf1f433460d20706d22c9", Type: "io.cozy.oauth.clients"}}, dir.NotSynchronizedOn)
		}
	})

	t.Run("ReplicatedNamesAreChecked", func(t *testing.T) {
		s := Sharing{
			SID: uuidv7(),
			Rules: []Rule{
				{
					Title:   "Test replicated names",
					DocType: consts.Files,
					Values:  []string{uuidv7()},
				},
			},
		}
		fs := inst.VFS()
		const rev1, rev2 = "4fff5291a41bf1f493460d2070694c5a", "96c72d35f3ad802484a61df501b0f1bb"
		const dirPath = "/Tree Shared with me/Test replicated names/Folder"
		dirID := uuidv7()
		require.NoError(t, s.CreateDir(inst, map[string]interface{}{
			"_id":        dirID,
			"_rev":       "1-" + rev1,
			"_revisions": map[string]interface{}{"start": float64(1), "ids": []interface{}{rev1}},
			"name":       "Folder",
		}, resolveResolution))

		file, err := vfs.NewFileDoc("file.txt", dirID, 0, nil, "text/plain", "text", time.Now(), false, false, false, nil)
		require.NoError(t, err)
		upload, err := fs.CreateFile(file, nil)
		require.NoError(t, err)
		require.NoError(t, upload.Close())
		file, err = fs.FileByID(file.ID())
		require.NoError(t, err)
		require.NotEmpty(t, file.MD5Sum)

		// A file renamed by the other member
		renamed := file.Clone().(*vfs.FileDoc)
		renamed.DocName = "../../Escaped.txt"
		renamed.DocRev = "2-" + rev2
		revs := RevsStruct{Start: 2, IDs: []string{rev2, strings.SplitN(file.Rev(), "-", 2)[1]}}
		_, err = s.SyncFile(inst, &FileDocWithRevisions{FileDoc: renamed, Revisions: revs})
		assert.ErrorIs(t, err, vfs.ErrIllegalFilename)
		file, err = fs.FileByID(file.ID())
		require.NoError(t, err)
		assert.Equal(t, "file.txt", file.DocName)
		pth, err := file.Path(fs)
		require.NoError(t, err)
		assert.Equal(t, dirPath+"/file.txt", pth)

		// A folder renamed by the other member
		err = s.ApplyBulkFiles(inst, DocsList{{
			"_id":        dirID,
			"_rev":       "2-" + rev2,
			"_revisions": map[string]interface{}{"start": float64(2), "ids": []interface{}{rev2, rev1}},
			"type":       consts.DirType,
			"name":       "../../Escaped",
		}})
		assert.ErrorIs(t, err, vfs.ErrIllegalFilename)
		dir, err := fs.DirByID(dirID)
		require.NoError(t, err)
		assert.Equal(t, "Folder", dir.DocName)
		assert.Equal(t, dirPath, dir.Fullpath)
	})

	t.Run("ReplicationInATrashedDir", func(t *testing.T) {
		s := Sharing{
			SID: uuidv7(),
			Rules: []Rule{
				{
					Title:   "Test trashed parent",
					DocType: consts.Files,
					Values:  []string{uuidv7()},
				},
			},
		}
		fs := inst.VFS()
		target := func(id, name, dirID, rev string, start int) map[string]interface{} {
			ids := []interface{}{rev}
			if start > 1 {
				ids = append(ids, "4fff5291a41bf1f493460d2070694c5a")
			}
			t := map[string]interface{}{
				"_id":        id,
				"_rev":       fmt.Sprintf("%d-%s", start, rev),
				"_revisions": map[string]interface{}{"start": float64(start), "ids": ids},
				"name":       name,
			}
			if dirID != "" {
				t["dir_id"] = dirID
			}
			return t
		}
		const rev1, rev2 = "4fff5291a41bf1f493460d2070694c5a", "96c72d35f3ad802484a61df501b0f1bb"

		parentID, movedID, createdID := uuidv7(), uuidv7(), uuidv7()
		require.NoError(t, s.CreateDir(inst, target(parentID, "Parent", "", rev1, 1), resolveResolution))
		require.NoError(t, s.CreateDir(inst, target(movedID, "Moved", "", rev1, 1), resolveResolution))
		moved, err := fs.DirByID(movedID)
		require.NoError(t, err)
		file, err := vfs.NewFileDoc("moved.txt", moved.DirID, 0, nil, "text/plain", "text", time.Now(), false, false, false, nil)
		require.NoError(t, err)
		upload, err := fs.CreateFile(file, nil)
		require.NoError(t, err)
		require.NoError(t, upload.Close())

		// The recipient puts the parent in its trash, and the owner goes on.
		parent, err := fs.DirByID(parentID)
		require.NoError(t, err)
		_, err = vfs.TrashDir(fs, parent)
		require.NoError(t, err)

		require.NoError(t, s.CreateDir(inst, target(createdID, "Created", parentID, rev1, 1), resolveResolution))
		created, err := fs.DirByID(createdID)
		require.NoError(t, err)
		assert.Equal(t, "/.cozy_trash/Parent/Created", created.Fullpath)

		var ref SharedRef
		require.NoError(t, couchdb.GetDoc(inst, consts.Shared, consts.Files+"/"+movedID, &ref))
		require.NoError(t, s.UpdateDir(inst, target(movedID, "Moved", parentID, rev2, 2), moved, &ref, resolveResolution))
		moved, err = fs.DirByID(movedID)
		require.NoError(t, err)
		assert.Equal(t, "/.cozy_trash/Parent/Moved", moved.Fullpath)

		file, err = fs.FileByID(file.ID())
		require.NoError(t, err)
		targetFile := file.Clone().(*vfs.FileDoc)
		targetFile.DirID = parentID
		targetFile.DocRev = "2-" + rev2
		revs := RevsStruct{Start: 2, IDs: []string{rev2, strings.SplitN(file.Rev(), "-", 2)[1]}}
		fileRef := SharedRef{
			SID:   consts.Files + "/" + file.ID(),
			Infos: map[string]SharedInfo{s.SID: {Rule: 0}},
		}
		require.NoError(t, s.updateFileMetadata(inst, &FileDocWithRevisions{FileDoc: targetFile, Revisions: revs}, file, &fileRef))
		file, err = fs.FileByID(file.ID())
		require.NoError(t, err)
		assert.Equal(t, parentID, file.DirID)

		// The directory of the sharing too can be created in a trashed folder.
		dir, err := (&Sharing{SID: uuidv7()}).CreateDirForSharing(inst, &Rule{Title: "Root", Values: []string{uuidv7()}}, parentID)
		require.NoError(t, err)
		assert.Equal(t, "/.cozy_trash/Parent/Root", dir.Fullpath)
	})

	t.Run("countFiles", func(t *testing.T) {
		tree := H{
			"test-countFiles/": H{
				"dir1/": H{
					"subdir1/": H{
						"file": nil, // 1
					},
					"subdir2/": H{
						"subsubdir/": H{
							"file": nil, // 2
						},
					},
				},
				"dir2/": H{
					"foo": nil, // 3
					"bar": nil, // 4
					"baz": nil, // 5
				},
				"dir3/": H{
					"courge": nil, // 6
				},
				"qux":  nil, // 7
				"quux": nil, // 8
			},
		}
		dir := createTree(t, inst.VFS(), tree, consts.RootDirID)

		s := Sharing{
			SID: uuidv7(),
			Rules: []Rule{
				{
					Title:   "Test countFiles",
					DocType: consts.Files,
					Values:  []string{dir.ID()},
				},
			},
		}
		assert.Equal(t, 8, s.countFiles(inst))
	})
}

type H map[string]H

func createTree(t *testing.T, fs vfs.VFS, tree H, dirID string) *vfs.DirDoc {
	t.Helper()

	var err error
	var dirdoc *vfs.DirDoc
	for name, children := range tree {
		if name[len(name)-1] == '/' {
			dirdoc, err = vfs.NewDirDoc(fs, name[:len(name)-1], dirID, nil)
			require.NoError(t, err)

			err = fs.CreateDir(dirdoc)
			require.NoError(t, err)

			createTree(t, fs, children, dirdoc.ID())
		} else {
			mime, class := vfs.ExtractMimeAndClassFromFilename(name)
			filedoc, err := vfs.NewFileDoc(name, dirID, -1, nil, mime, class, time.Now(), false, false, false, nil)
			require.NoError(t, err)

			f, err := fs.CreateFile(filedoc, nil)
			require.NoError(t, err)

			err = f.Close()
			require.NoError(t, err)
		}
	}
	return dirdoc
}

// TestValidateDriveRoot_ReadOnlyRecipientParent covers the new additive gate:
// when the current instance is a read-only recipient of an active parent
// sharing, creating a child sharing on a sub-folder is rejected with
// ErrParentReadOnly.
func TestValidateDriveRoot_ReadOnlyRecipientParent(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	fs := inst.VFS()

	tree := H{"parent/": H{"child/": H{}}}
	parent := createTree(t, fs, tree, consts.RootDirID)
	child, err := fs.DirByPath(parent.Fullpath + "/child")
	require.NoError(t, err)

	// Active additive sharing on the parent, local instance is read-only recipient.
	createActiveRecipientSharing(t, inst, parent.ID(), true)

	_, _, err = ValidateDriveRoot(inst, child.ID())
	assert.ErrorIs(t, err, ErrParentReadOnly)
}

// TestValidateDriveRoot_ReadOnlyRecipientParentFile is the file-root variant:
// a file inside a read-only shared parent cannot be shared as a child.
func TestValidateDriveRoot_ReadOnlyRecipientParentFile(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	fs := inst.VFS()

	tree := H{"parent/": H{"nested.txt": H{}}}
	parent := createTree(t, fs, tree, consts.RootDirID)
	file, err := fs.FileByPath(parent.Fullpath + "/nested.txt")
	require.NoError(t, err)

	createActiveRecipientSharing(t, inst, parent.ID(), true)

	_, _, err = ValidateDriveRoot(inst, file.ID())
	assert.ErrorIs(t, err, ErrParentReadOnly)
}

// TestValidateDriveRoot_WriteRecipientParentAllowed is the positive
// counterpart: a write recipient of the parent can create the child sharing.
func TestValidateDriveRoot_WriteRecipientParentAllowed(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	fs := inst.VFS()

	tree := H{"parent/": H{"child/": H{}}}
	parent := createTree(t, fs, tree, consts.RootDirID)
	child, err := fs.DirByPath(parent.Fullpath + "/child")
	require.NoError(t, err)

	// Active additive sharing on the parent, local instance is read-write recipient.
	createActiveRecipientSharing(t, inst, parent.ID(), false)

	dir, file, err := ValidateDriveRoot(inst, child.ID())
	require.NoError(t, err)
	require.NotNil(t, dir)
	require.Nil(t, file)
}

// TestValidateDriveRoot_NestedOwnerAllowed confirms the owner of a parent
// sharing can create a child sharing (owner is read-write on its own sharing).
func TestValidateDriveRoot_NestedOwnerAllowed(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	fs := inst.VFS()

	tree := H{"parent/": H{"child/": H{}}}
	parent := createTree(t, fs, tree, consts.RootDirID)
	child, err := fs.DirByPath(parent.Fullpath + "/child")
	require.NoError(t, err)

	// Owner sharing on the parent (active).
	createActiveDirSharing(t, inst, parent.ID())

	dir, _, err := ValidateDriveRoot(inst, child.ID())
	require.NoError(t, err)
	require.NotNil(t, dir)
}

func TestTransformFileToSentWithoutDirID(t *testing.T) {
	key := []byte{1, 15, 0, 7, 3, 12, 9, 4, 2, 11, 5, 14, 6, 8, 10, 13}
	newDoc := func() map[string]interface{} {
		return map[string]interface{}{
			"_id":  "0f8a3d2e5b1c4d6e7f8091a2b3c4d5e6",
			"type": consts.DirType,
			"referenced_by": []interface{}{
				map[string]interface{}{"type": "io.cozy.photos.albums", "id": "123"},
				map[string]interface{}{"type": "io.cozy.photos.albums", "id": "456"},
			},
		}
	}

	t.Run("referenced_by rule", func(t *testing.T) {
		s := &Sharing{Rules: []Rule{{
			Title:    "photos",
			DocType:  consts.Files,
			Selector: couchdb.SelectorReferencedBy,
			Values:   []string{"io.cozy.photos.albums/123"},
		}}}
		doc := newDoc()
		s.TransformFileToSent(doc, key, 0)

		refs := doc[couchdb.SelectorReferencedBy].([]interface{})
		require.Len(t, refs, 1)
		assert.Equal(t, XorID("123", key), refs[0].(map[string]interface{})["id"])
	})

	t.Run("id rule", func(t *testing.T) {
		s := &Sharing{Rules: []Rule{{
			Title:   "folder",
			DocType: consts.Files,
			Values:  []string{"0f8a3d2e5b1c4d6e7f8091a2b3c4d5e6"},
		}}}
		doc := newDoc()
		s.TransformFileToSent(doc, key, 0)

		assert.NotContains(t, doc, couchdb.SelectorReferencedBy)
		assert.NotContains(t, doc, "dir_id")
	})
}
