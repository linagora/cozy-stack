package driveevents

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/metadata"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFileChanged(t *testing.T) {
	type emitted struct {
		eventType string
		file      *File
	}
	var got []emitted
	emit = func(_ prefixer.Prefixer, eventType string, data any) {
		got = append(got, emitted{eventType, data.(*File)})
	}
	// The hooks the sharing package set: the other tests of the package need them
	prevDriveOf, prevDriveName, prevDriveMembers := DriveOf, DriveName, DriveMembers
	DriveMembers = nil
	DriveOf = func(_ prefixer.Prefixer, doc *vfs.FileDoc) string {
		if doc.DirID == "d2" {
			return "drive-1"
		}
		return ""
	}
	alice := &Actor{Sub: "alice", Email: "alice@example.net"}
	realActorOfDomain := actorOfDomain
	actorOfDomain = func(domain string) *Actor {
		if domain == "alice.example" {
			return alice
		}
		return nil
	}
	DriveName = func(domain, sharingID string) string {
		return map[string]string{"alice.example/drive-1": "Team", "bob.example/drive-9": "Nine"}[domain+"/"+sharingID]
	}
	t.Cleanup(func() {
		emit = Emit
		DriveOf, DriveName, DriveMembers = prevDriveOf, prevDriveName, prevDriveMembers
		actorOfDomain = realActorOfDomain
	})
	// The time of each write is checked once, then left out of the comparisons
	timed := func() {
		t.Helper()
		for _, e := range got {
			require.False(t, e.file.UpdatedAt.IsZero(), e.eventType)
			e.file.UpdatedAt = time.Time{}
			if e.file.From != nil {
				require.False(t, e.file.From.UpdatedAt.IsZero(), e.eventType)
				e.file.From.UpdatedAt = time.Time{}
			}
		}
	}
	db := prefixer.NewPrefixer(0, "alice.example", "alice")

	meta := vfs.Metadata{ExternalIDKey: "doc-1"}
	file := &vfs.FileDoc{DocID: "f1", DocName: "a.docs-note", DirID: "d1", Mime: pointerMime, Metadata: meta}
	trashed := &vfs.FileDoc{DocID: "f1", DocName: "a.docs-note", DirID: consts.TrashDirID, Trashed: true, Mime: pointerMime, Metadata: meta}
	moved := &vfs.FileDoc{DocID: "f1", DocName: "a.docs-note", DirID: "d2", Mime: pointerMime, Metadata: meta}
	renamed := &vfs.FileDoc{DocID: "f1", DocName: "b.docs-note", DirID: "d1", Mime: pointerMime, Metadata: meta}
	copied, err := vfs.CreateFileDocCopy(file, "", "")
	require.NoError(t, err)
	copied.DocID = "f2"
	created := &vfs.FileDoc{DocID: "f3", DocName: "new.docs-note", DirID: "d1", Mime: pointerMime, Metadata: meta}
	leaving := &vfs.FileDoc{DocID: "f1", DocName: "a.docs-note", DirID: "d1", Mime: pointerMime, Metadata: meta}
	leaving.MarkMovedTo(vfs.FileRef{ID: "f9", Instance: "bob.example", DirID: "d9", DriveID: "drive-9"})
	plain := &vfs.FileDoc{DocID: "p1", DocName: "report.pdf", DirID: "d1"}
	plainRenamed := &vfs.FileDoc{DocID: "p1", DocName: "report2.pdf", DirID: "d1"}

	fileChanged(db, file, trashed)
	fileChanged(db, trashed, file)
	fileChanged(db, file, moved)
	fileChanged(db, file, renamed)
	fileChanged(db, nil, copied)
	fileChanged(db, nil, created)
	fileChanged(db, trashed, nil)
	fileChanged(db, leaving, nil)
	// A file that points to nothing has no event
	fileChanged(db, nil, plain)
	fileChanged(db, plain, plainRenamed)
	fileChanged(db, plain, nil)

	types := make([]string, len(got))
	for i, e := range got {
		types[i] = e.eventType
	}
	assert.Equal(t, []string{FileTrashed, FileRestored, FileMoved, FileUpdated, FileCopied, FileCreated, FileDestroyed, FileMoved}, types)
	timed()
	assert.True(t, got[0].file.Trashed)
	assert.False(t, got[1].file.Trashed)
	assert.Equal(t, "Team", got[2].file.DriveName)
	assert.Equal(t, "Nine", got[7].file.DriveName)
	// A move names the folder it left, and the owner of the instance
	assert.Equal(t, &File{ID: "f1", Instance: "alice.example", DirID: "d1"}, got[2].file.From)
	assert.Equal(t, alice, got[2].file.Actor)
	// Moved into the folder of a drive: the event names the drive
	assert.Equal(t, "drive-1", got[2].file.DriveID)
	assert.Equal(t, "", got[3].file.DriveID)
	assert.Equal(t, "b.docs-note", got[3].file.Name)
	assert.Equal(t, &File{ID: "f1", Instance: "alice.example", Name: "a.docs-note"}, got[3].file.From, "an update names the previous name")
	assert.Equal(t, &File{ID: "f1", Instance: "alice.example"}, got[4].file.From)
	assert.Nil(t, got[5].file.From)
	assert.Equal(t, "f9", got[7].file.ID)
	assert.Equal(t, "bob.example", got[7].file.Instance)
	assert.Equal(t, "d9", got[7].file.DirID)
	assert.Equal(t, "drive-9", got[7].file.DriveID)
	assert.Equal(t, &File{ID: "f1", Instance: "alice.example", DirID: "d1", Name: "a.docs-note", Mime: pointerMime, Metadata: meta, Actor: alice}, got[7].file.From)
	assert.Equal(t, alice, got[7].file.Actor, "the person who moved it, from the instance it left")

	// Moved out of a drive: the event names the drive it left
	got = nil
	fileChanged(db, moved, file)
	require.Len(t, got, 1)
	timed()
	assert.Equal(t, &File{ID: "f1", Instance: "alice.example", DirID: "d2", DriveID: "drive-1"}, got[0].file.From)
}

func TestNobodyActsOnAnOrganizationInstance(t *testing.T) {
	org := &instance.Instance{Domain: "acme.example.net", OrgID: "acme", OIDCID: "acme"}
	assert.Nil(t, actorOfInstance(org))
	assert.Nil(t, actorOfInstance(&instance.Instance{Domain: "bob.example.net", OrgID: "acme"}))
}

func TestAFileEventNamesTheMemberWhoWroteIt(t *testing.T) {
	var got []*File
	emit = func(_ prefixer.Prefixer, _ string, data any) { got = append(got, data.(*File)) }
	t.Cleanup(func() { emit = Emit })
	db := prefixer.NewPrefixer(0, "alice.example", "alice")
	meta := vfs.Metadata{ExternalIDKey: "doc-1"}
	file := &vfs.FileDoc{DocID: "f1", DocName: "a.docs-note", DirID: "d1", Mime: pointerMime, Metadata: meta}
	trashed := &vfs.FileDoc{DocID: "f1", DocName: "a.docs-note", DirID: "d1", Mime: pointerMime, Metadata: meta, Trashed: true}
	byBob := vfs.Gesture{By: vfs.ByMember, Author: &vfs.Author{Instance: "https://bob.example", Email: "bob@example.net"}}
	trashed.MarkGesture(byBob)

	fileChanged(db, file, trashed)
	fileChanged(db, trashed, file)
	require.Len(t, got, 2)
	assert.Equal(t, &Author{Instance: "https://bob.example", Email: "bob@example.net"}, got[0].Author)
	assert.Nil(t, got[1].Author, "a write of the owner, or of the service, names no author")

	// A member takes the file to another instance: the move is hers, not the
	// one of the owner of the instance it left
	got = nil
	leaving := &vfs.FileDoc{DocID: "f1", DocName: "a.docs-note", DirID: "d1", Mime: pointerMime, Metadata: meta}
	leaving.MarkMovedTo(vfs.FileRef{ID: "f9", Instance: "bob.example", DirID: "d9"})
	leaving.MarkGesture(byBob)
	fileChanged(db, leaving, nil)
	require.Len(t, got, 1)
	assert.Equal(t, vfs.ByMember, got[0].By)
	assert.Equal(t, &Author{Instance: "https://bob.example", Email: "bob@example.net"}, got[0].Author)
}

func TestTheArrivalOfAMovedPointerIsNoCreation(t *testing.T) {
	var got []string
	emit = func(_ prefixer.Prefixer, eventType string, _ any) { got = append(got, eventType) }
	t.Cleanup(func() { emit = Emit })
	db := prefixer.NewPrefixer(0, "alice.example", "alice")
	arrival := &vfs.FileDoc{DocID: "f2", DocName: "a.docs-note", DirID: "d1", Mime: pointerMime, Metadata: vfs.Metadata{ExternalIDKey: "doc-1"}}
	arrival.MarkMovedFrom(vfs.FileRef{ID: "f1", Instance: "bob.example"})
	fileChanged(db, nil, arrival)
	assert.Empty(t, got)
}

func TestMetadataChangedWithStructuredValues(t *testing.T) {
	old := vfs.Metadata{ExternalIDKey: []any{"a"}, ExternalRoleKey: map[string]any{"r": 1}}
	same := vfs.Metadata{ExternalIDKey: []any{"a"}, ExternalRoleKey: map[string]any{"r": 1}}
	other := vfs.Metadata{ExternalIDKey: []any{"b"}, ExternalRoleKey: map[string]any{"r": 1}}
	assert.NotPanics(t, func() {
		assert.False(t, metadataChanged(old, same))
		assert.True(t, metadataChanged(old, other))
	})
}

func TestWrittenBy(t *testing.T) {
	now := time.Now()
	doc := &vfs.FileDoc{CozyMetadata: &vfs.FilesCozyMetadata{}}
	doc.CozyMetadata.UpdatedByApps = []*metadata.UpdatedByAppEntry{
		{Slug: "drive", Date: now},
		{Slug: "docs-side-service", Date: now.Add(-time.Hour)},
	}
	// The entry dated at the write, not the last of the list
	assert.Equal(t, "drive", writtenBy(doc, now))
	// A client that names no app: the latest entry is older than the write
	assert.Equal(t, "", writtenBy(doc, now.Add(time.Minute)))
	assert.Equal(t, "", writtenBy(&vfs.FileDoc{}, now))
}

const pointerMime = "application/vnd.twake.docs"

// The event of a move to another instance is published in the stream of the
// organisation it left: the members of a drive of another organisation stay
// out of it (MOV-22)
func TestAMoveToAnotherInstanceCarriesTheMembersOfTheSameOrganisationOnly(t *testing.T) {
	var got []*File
	emit = func(_ prefixer.Prefixer, _ string, data any) { got = append(got, data.(*File)) }
	prevMembers, prevOrg := DriveMembers, orgOfDomain
	var reads []string
	var readAt time.Time
	DriveMembers = func(domain, sharingID string) []DriveMember {
		reads = append(reads, domain+"/"+sharingID)
		readAt = time.Now().UTC()
		return []DriveMember{{Member: "https://carol.example", Status: "ready"}}
	}
	orgOfDomain = func(domain string) string {
		return map[string]string{"alice.example": "acme", "bob.example": "acme", "zoe.example": "beta"}[domain]
	}
	t.Cleanup(func() { emit = Emit; DriveMembers, orgOfDomain = prevMembers, prevOrg })
	db := prefixer.NewPrefixer(0, "alice.example", "alice")
	move := func(to string) *File {
		t.Helper()
		got = nil
		leaving := &vfs.FileDoc{DocID: "f1", DocName: "a.docs-note", DirID: "d1", Mime: pointerMime, Metadata: vfs.Metadata{ExternalIDKey: "doc-1"}}
		leaving.MarkMovedTo(vfs.FileRef{ID: "f9", Instance: to, DirID: "d9", DriveID: "drive-9"})
		fileChanged(db, leaving, nil)
		require.Len(t, got, 1)
		return got[0]
	}

	same := move("bob.example")
	assert.Equal(t, []DriveMember{{Member: "https://carol.example", Status: "ready"}}, same.DriveMembers)
	require.NotNil(t, same.DriveMembersAt)
	assert.False(t, same.DriveMembersAt.After(readAt), "the time of the list is taken before it is read")

	other := move("zoe.example")
	assert.Nil(t, other.DriveMembers)
	assert.Nil(t, other.DriveMembersAt)
	assert.Equal(t, []string{"bob.example/drive-9"}, reads, "the drive of another organisation is not even read")
}

// A file is a pointer only with a mime the config declares: without the list,
// none is
func TestOnlyADeclaredPointerMimeMakesAPointer(t *testing.T) {
	meta := vfs.Metadata{ExternalIDKey: "doc-1"}
	pointer := &vfs.FileDoc{DocName: "Plan.docs-note", Mime: "application/vnd.twake.docs", Metadata: meta}
	invented := &vfs.FileDoc{DocName: "x.bin", Mime: "application/x-invented", Metadata: meta}
	prev := pointerMimes
	t.Cleanup(func() { pointerMimes = prev })

	pointerMimes = func() []string { return nil }
	assert.False(t, IsPointer(pointer), "no list, no pointer")
	assert.False(t, IsPointer(invented), "no list, no pointer")

	pointerMimes = func() []string { return []string{"application/vnd.twake.docs"} }
	for _, mime := range []string{"application/pdf", "text/plain", "application/octet-stream", ""} {
		doc := &vfs.FileDoc{DocName: "Plan.docs-note", Mime: mime, Metadata: meta}
		assert.False(t, IsPointer(doc), "mime %q", mime)
	}
	assert.False(t, IsPointer(invented), "a mime the list does not have")
	assert.True(t, IsPointer(pointer))
	other := &vfs.FileDoc{DocName: "Plan.sheet", Mime: "application/vnd.other.sheet", Metadata: meta}
	assert.False(t, IsPointer(other), "a mime the list does not have")
}

// The event of a link names the files it shares and the rights it gives on
// them, and nothing of its other rules (fuzz of 30/11, 13)
func TestALinkEventNamesOnlyTheSharedFilesAndTheirVerbs(t *testing.T) {
	var got []*Link
	emit = func(_ prefixer.Prefixer, _ string, data any) { got = append(got, data.(*Link)) }
	t.Cleanup(func() { emit = Emit })
	db := prefixer.NewPrefixer(0, "alice.example", "alice")
	p := &permission.Permission{PID: "perm-1", Type: permission.TypeShareByLink, Permissions: permission.Set{
		{Type: consts.Files, Verbs: permission.Verbs(permission.GET), Values: []string{"f1", ""}},
		{Type: consts.Files, Verbs: permission.Verbs(permission.DELETE), Selector: "referenced_by", Values: []string{"f1"}},
		{Type: consts.Contacts, Verbs: permission.Verbs(permission.PUT), Values: []string{"c1"}},
	}}
	linkChanged(db, permission.LinkCreated, p)
	if assert.Len(t, got, 1) {
		assert.Equal(t, []string{"f1"}, got[0].FileIDs)
		assert.ElementsMatch(t, []string{"GET"}, got[0].Verbs)
	}
	got = nil
	empty := &permission.Permission{PID: "perm-2", Type: permission.TypeShareByLink, Permissions: permission.Set{
		{Type: consts.Files, Verbs: permission.Verbs(permission.GET), Values: []string{""}},
	}}
	linkChanged(db, permission.LinkCreated, empty)
	assert.Empty(t, got)
}
