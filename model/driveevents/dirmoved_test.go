package driveevents_test

import (
	"os"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/driveevents"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	os.Exit(testutils.RunTestMainWithCouchDB(m))
}

func reloadFile(t *testing.T, fs vfs.VFS, id string) *vfs.FileDoc {
	t.Helper()
	f, err := fs.FileByID(id)
	require.NoError(t, err)
	return f
}

func TestAFolderMadeADriveTellsItsPointers(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	fs := inst.VFS()
	var moved []*driveevents.File
	t.Cleanup(driveevents.SetEmit(func(_ prefixer.Prefixer, eventType string, data any) {
		if eventType == driveevents.FileMoved {
			moved = append(moved, data.(*driveevents.File))
		}
	}))

	dir, err := vfs.MkdirAll(fs, "/Projects")
	require.NoError(t, err)
	doc, err := vfs.NewFileDoc("Plan.docs-note", dir.ID(), 0, nil, "application/vnd.twake.docs", "", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	doc.Metadata = vfs.Metadata{"externalId": "doc-1"}
	f, err := fs.CreateFile(doc, nil)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	s, err := sharing.CreateDrive(inst, dir.ID(), "Projects", "")
	require.NoError(t, err)
	_, err = s.Create(inst)
	require.NoError(t, err)

	require.Len(t, moved, 1)
	assert.Equal(t, doc.ID(), moved[0].ID)
	assert.Equal(t, s.SID, moved[0].DriveID)
	assert.Empty(t, moved[0].From.DriveID)
	assert.Equal(t, dir.ID(), moved[0].From.DirID)
}

func TestAFolderMovedAcrossDrivesTellsItsPointers(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	fs := inst.VFS()

	var moved []*driveevents.File
	t.Cleanup(driveevents.SetEmit(func(_ prefixer.Prefixer, eventType string, data any) {
		if eventType == driveevents.FileMoved {
			moved = append(moved, data.(*driveevents.File))
		}
	}))

	drive := func(sid, name string) *vfs.DirDoc {
		root, err := vfs.MkdirAll(fs, "/"+name)
		require.NoError(t, err)
		require.NoError(t, couchdb.CreateNamedDocWithDB(inst, &sharing.Sharing{
			SID: sid, Drive: true, Active: true, Owner: true,
			Members: []sharing.Member{{Instance: "https://" + inst.Domain, Status: sharing.MemberStatusOwner}, {Instance: "https://bob.example", Status: sharing.MemberStatusReady}},
			Rules:   []sharing.Rule{{Title: name, DocType: consts.Files, Values: []string{root.ID()}}},
		}))
		return root
	}
	pointer := func(dir *vfs.DirDoc, name, externalID string) *vfs.FileDoc {
		doc, err := vfs.NewFileDoc(name, dir.ID(), 0, nil, "application/vnd.twake.docs", "", time.Now(), false, false, false, nil)
		require.NoError(t, err)
		doc.Metadata = vfs.Metadata{"externalId": externalID}
		f, err := fs.CreateFile(doc, nil)
		require.NoError(t, err)
		require.NoError(t, f.Close())
		return doc
	}
	// What drives/move does within an instance: a metadata-only move of the folder
	moveTo := func(dir *vfs.DirDoc, dest *vfs.DirDoc) {
		t.Helper()
		patch := &vfs.DocPatch{DirID: &dest.DocID}
		_, err := vfs.ModifyDirMetadata(fs, dir, patch)
		require.NoError(t, err)
	}
	reload := func(id string) *vfs.DirDoc {
		d, err := fs.DirByID(id)
		require.NoError(t, err)
		return d
	}
	byExternalID := func() map[string]*driveevents.File {
		out := map[string]*driveevents.File{}
		for _, f := range moved {
			out[f.Metadata["externalId"].(string)] = f
		}
		return out
	}

	team := drive("drive-team", "Team")
	other := drive("drive-other", "Other")
	plain, err := vfs.MkdirAll(fs, "/Plain")
	require.NoError(t, err)
	hr, err := vfs.Mkdir(fs, "/Team/HR", nil)
	require.NoError(t, err)
	sub, err := vfs.Mkdir(fs, "/Team/HR/Sub", nil)
	require.NoError(t, err)
	p1 := pointer(hr, "One.docs-note", "doc-1")
	p2 := pointer(sub, "Two.docs-note", "doc-2")
	before := time.Now()
	time.Sleep(10 * time.Millisecond)

	t.Run("OutOfTheDrive", func(t *testing.T) {
		moved = nil
		moveTo(reload(hr.ID()), plain)
		events := byExternalID()
		require.Len(t, events, 2)
		assert.Equal(t, "drive-team", events["doc-1"].From.DriveID)
		assert.Empty(t, events["doc-1"].DriveID)
		assert.Equal(t, hr.ID(), events["doc-1"].From.DirID)
		assert.Equal(t, hr.ID(), events["doc-1"].DirID)
		assert.Equal(t, p1.ID(), events["doc-1"].ID)
		assert.Equal(t, p1.ID(), events["doc-1"].From.ID)
		assert.Equal(t, sub.ID(), events["doc-2"].From.DirID, "the folder of the file, not the moved one")
		assert.Equal(t, "drive-team", events["doc-2"].From.DriveID)
		assert.Nil(t, events["doc-1"].DriveMembers, "out of any drive: no members")

		f, err := fs.FileByID(p2.ID())
		require.NoError(t, err)
		assert.True(t, f.CozyMetadata.UpdatedAt.After(before), "a sync read before the move must not take it for a copy")
	})

	t.Run("IntoADrive", func(t *testing.T) {
		moved = nil
		moveTo(reload(hr.ID()), other)
		events := byExternalID()
		require.Len(t, events, 2)
		assert.Empty(t, events["doc-1"].From.DriveID)
		assert.Equal(t, "drive-other", events["doc-1"].DriveID)
		assert.Equal(t, "drive-other", events["doc-2"].DriveID)
	})

	t.Run("FromADriveToAnother", func(t *testing.T) {
		moved = nil
		moveTo(reload(hr.ID()), team)
		events := byExternalID()
		require.Len(t, events, 2)
		assert.Equal(t, "drive-other", events["doc-1"].From.DriveID)
		assert.Equal(t, "drive-team", events["doc-1"].DriveID)
		// The members of the drive entered come with the move (MOV-22)
		for _, id := range []string{"doc-1", "doc-2"} {
			assert.Contains(t, events[id].DriveMembers, driveevents.DriveMember{Member: "https://bob.example", Status: sharing.MemberStatusReady}, id)
			assert.NotNil(t, events[id].DriveMembersAt, id)
		}
	})

	t.Run("APointerFromADriveToAnother", func(t *testing.T) {
		// A pointer of its own: the events of the folder moves above do not name it
		p3 := pointer(team, "Three.docs-note", "doc-3")
		moved = nil
		_, err := vfs.ModifyFileMetadata(fs, reloadFile(t, fs, p3.ID()), &vfs.DocPatch{DirID: &other.DocID})
		require.NoError(t, err)
		event := byExternalID()["doc-3"]
		require.NotNil(t, event)
		assert.Equal(t, "drive-other", event.DriveID)
		assert.Contains(t, event.DriveMembers, driveevents.DriveMember{Member: "https://bob.example", Status: sharing.MemberStatusReady})
		assert.NotNil(t, event.DriveMembersAt)
	})

	t.Run("NoDriveBoundaryNoEvent", func(t *testing.T) {
		inside, err := vfs.Mkdir(fs, "/Team/Inside", nil)
		require.NoError(t, err)
		moved = nil
		moveTo(reload(hr.ID()), inside)
		assert.Empty(t, moved)
	})
}
