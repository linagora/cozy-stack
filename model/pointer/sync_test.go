package pointer

import (
	"context"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/tests/testutils"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSync(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Docs"}
	// The guards compare with the real times of the files: the reads are dated around now
	t0 := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	yes, no := true, false

	ensure := func(it Item) *vfs.FileDoc {
		t.Helper()
		it.Op, it.Instance = OpEnsure, inst.Domain
		if it.AsOf.IsZero() {
			it.AsOf = t0
		}
		_, err := Apply(b, &it)
		require.NoError(t, err)
		f, err := FindByExternalID(inst, it.ExternalID)
		require.NoError(t, err)
		return f
	}
	exists := func(f *vfs.FileDoc) bool {
		t.Helper()
		_, err := inst.VFS().FileByID(f.ID())
		return err == nil
	}

	// A shared drive this instance owns: its pointers follow the drive grants
	team, err := vfs.MkdirAll(inst.VFS(), "/Team")
	require.NoError(t, err)
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, &sharing.Sharing{
		SID: "drive-team", Drive: true, Active: true, Owner: true,
		Members: []sharing.Member{{Instance: "https://" + inst.Domain, Status: sharing.MemberStatusOwner}, {Instance: "https://bob.example", Status: sharing.MemberStatusReady}},
		Rules:   []sharing.Rule{{Title: "Team", DocType: consts.Files, Values: []string{team.ID()}}},
	}))

	kept := ensure(Item{ExternalID: "doc-kept", Name: "Kept.docs-note", Role: "reader"})
	gone := ensure(Item{ExternalID: "doc-gone", Name: "Gone.docs-note"})
	inTeam := ensure(Item{ExternalID: "doc-team", Name: "Team.docs-note", DirID: team.ID()})
	// Newer than the read of the sync below, within the skew a command may have
	newer := ensure(Item{ExternalID: "doc-newer", Name: "Newer.docs-note", AsOf: time.Now().UTC().Add(2 * time.Minute)})
	renamed := ensure(Item{ExternalID: "doc-renamed", Name: "Old.docs-note"})
	toTrash := ensure(Item{ExternalID: "doc-trash", Name: "Trash.docs-note", Role: "owner"})
	toRestore := ensure(Item{ExternalID: "doc-restore", Name: "Restore.docs-note", Role: "owner"})
	_, err = Apply(b, &Item{Op: OpTrash, Instance: inst.Domain, ExternalID: "doc-restore", AsOf: t0})
	require.NoError(t, err)
	// A second file for the same document, as a lost command could leave
	second, err := Ensure(inst, b, &Item{ExternalID: "doc-kept", Name: "Kept.docs-note", Role: "reader", AsOf: t0}, nil)
	require.NoError(t, err)
	// A pointer of another app
	other, err := Ensure(inst, &Batch{App: "other", Mime: "application/x-other", Folder: "Other"}, &Item{ExternalID: "doc-other", Name: "Other.x", AsOf: t0}, nil)
	require.NoError(t, err)
	// A pointer in a folder put in the trash: it keeps no restore path
	box, err := vfs.MkdirAll(inst.VFS(), "/Box")
	require.NoError(t, err)
	inBox := ensure(Item{ExternalID: "doc-box", Name: "Box.docs-note", DirID: box.ID()})
	_, err = vfs.TrashDir(inst.VFS(), box)
	require.NoError(t, err)
	original := ensure(Item{ExternalID: "doc-copied", Name: "Copied.docs-note"})
	touched := ensure(Item{ExternalID: "doc-touched", Name: "Touched.docs-note"})

	// The read of the sync, then what a person does in Drive before it is applied
	time.Sleep(10 * time.Millisecond)
	t1 := time.Now().UTC()
	time.Sleep(10 * time.Millisecond)
	copied, err := Ensure(inst, b, &Item{ExternalID: "doc-copied", Name: "Copied (copy).docs-note", AsOf: t0}, nil)
	require.NoError(t, err)
	moved := touched.Clone().(*vfs.FileDoc)
	moved.CozyMetadata.UpdatedAt = time.Now()
	require.NoError(t, inst.VFS().UpdateFileDoc(touched, moved))

	body := map[string]any{"app": b.App, "mime": b.Mime, "folder": b.Folder, "items": []any{map[string]any{
		"op": "sync", "instance": inst.Domain, "scope": "personal", "asOf": t1,
		"wanted": []map[string]any{
			{"externalId": "doc-kept", "name": "Kept.docs-note", "role": "reader"},
			{"externalId": "doc-renamed", "name": "New.docs-note"},
			{"externalId": "doc-created", "name": "Created.docs-note", "role": "editor"},
			{"externalId": "doc-trash", "name": "Trash.docs-note", "role": "owner", "onlyIfExists": true, "trashed": yes},
			{"externalId": "doc-restore", "name": "Restore.docs-note", "role": "owner", "trashed": no},
			{"externalId": "doc-absent", "name": "Absent.docs-note", "role": "owner", "onlyIfExists": true, "trashed": yes},
			{"externalId": "doc-copied", "name": "Copied.docs-note"},
		},
	}}}
	require.NoError(t, NewHandler(nil).Handle(context.Background(), amqp.Delivery{RoutingKey: RoutingKeyBatch, Body: mustJSON(t, body)}))

	t.Run("AnUnchangedPointerIsNotWritten", func(t *testing.T) {
		f, err := inst.VFS().FileByID(kept.ID())
		require.NoError(t, err)
		assert.Equal(t, kept.Rev(), f.Rev())
		assert.Equal(t, t0.Format(time.RFC3339Nano), f.Metadata[ExternalAsOfKey])
	})
	t.Run("TheSyncLeavesItsMark", func(t *testing.T) {
		mark, err := readSyncMark(inst, b.Mime)
		require.NoError(t, err)
		assert.True(t, mark.Equal(t1), "mark %s, sync read at %s", mark, t1)
	})
	t.Run("APointerInAFolderPutInTheTrashStays", func(t *testing.T) {
		f, err := inst.VFS().FileByID(inBox.ID())
		require.NoError(t, err)
		require.True(t, f.Trashed)
		assert.Empty(t, f.RestorePath)
	})
	t.Run("ACopyMadeInDriveAfterTheReadStays", func(t *testing.T) {
		assert.True(t, exists(original))
		assert.True(t, exists(copied))
	})
	t.Run("APointerAPersonChangedAfterTheReadStays", func(t *testing.T) {
		assert.True(t, exists(touched))
	})
	t.Run("ASecondFileForTheSameDocumentGoes", func(t *testing.T) {
		assert.False(t, exists(second))
	})
	t.Run("APointerNotWantedGoes", func(t *testing.T) {
		assert.False(t, exists(gone))
	})
	t.Run("ThePointersOfAnOwnedDriveStay", func(t *testing.T) {
		assert.True(t, exists(inTeam))
	})
	t.Run("APointerWrittenAfterTheSyncStays", func(t *testing.T) {
		assert.True(t, exists(newer))
	})
	t.Run("ThePointersOfAnotherAppStay", func(t *testing.T) {
		assert.True(t, exists(other))
	})
	t.Run("AWantedPointerIsRenamedOrCreated", func(t *testing.T) {
		f, err := inst.VFS().FileByID(renamed.ID())
		require.NoError(t, err)
		assert.Equal(t, "New.docs-note", f.DocName)
		created, err := FindByExternalID(inst, "doc-created")
		require.NoError(t, err)
		require.NotNil(t, created)
		assert.Equal(t, "editor", created.Metadata[ExternalRoleKey])
	})
	t.Run("TheTrashFollowsTheWantedState", func(t *testing.T) {
		f, err := inst.VFS().FileByID(toTrash.ID())
		require.NoError(t, err)
		assert.True(t, f.Trashed)
		f, err = inst.VFS().FileByID(toRestore.ID())
		require.NoError(t, err)
		assert.False(t, f.Trashed)
		absent, err := FindByExternalID(inst, "doc-absent")
		require.NoError(t, err)
		assert.Nil(t, absent, "onlyIfExists creates nothing")
	})
	t.Run("ASyncWithoutScopeIsDropped", func(t *testing.T) {
		_, err := Apply(b, &Item{Op: OpSync, Instance: inst.Domain, AsOf: t1})
		assert.ErrorIs(t, err, errDefinitive)
	})
}

func TestUnchanged(t *testing.T) {
	f := &vfs.FileDoc{DocName: "Plan (2).docs-note", Metadata: vfs.Metadata{ExternalRoleKey: "reader"}}
	assert.True(t, unchanged(f, Wanted{Name: "Plan.docs-note", Role: "reader"}), "the suffix the stack took")
	assert.False(t, unchanged(f, Wanted{Name: "Plan.docs-note", Role: "editor"}))
	assert.False(t, unchanged(f, Wanted{Name: "Other.docs-note", Role: "reader"}))
	trashed := true
	assert.False(t, unchanged(f, Wanted{Name: "Plan.docs-note", Role: "reader", Trashed: &trashed}))
}

// Only a suffix uniqueName writes is the one of the stack: any other is a
// name a person gave (fuzz of 30/11, 09)
func TestUnchangedOnlyTakesTheSuffixesOfUniqueName(t *testing.T) {
	wanted := Wanted{Name: "A.docs-note", Role: "reader"}
	for _, name := range []string{"A (2).docs-note", "A (99).docs-note"} {
		f := &vfs.FileDoc{DocName: name, Metadata: vfs.Metadata{ExternalRoleKey: "reader"}}
		assert.True(t, unchanged(f, wanted), name)
	}
	for _, name := range []string{"A (0).docs-note", "A (1).docs-note", "A (02).docs-note", "A (100).docs-note"} {
		f := &vfs.FileDoc{DocName: name, Metadata: vfs.Metadata{ExternalRoleKey: "reader"}}
		assert.False(t, unchanged(f, wanted), name)
	}
}

func TestDescribe(t *testing.T) {
	h := NewHandler(nil)
	err := h.Handle(context.Background(), amqp.Delivery{RoutingKey: RoutingKeyDescribe, Body: []byte(`{"instance":""}`)})
	assert.ErrorIs(t, err, rabbitmq.ErrMalformed)
	if testing.Short() {
		return
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	// A drive the instance does not have publishes nothing, and is not retried
	assert.NoError(t, h.Handle(context.Background(), amqp.Delivery{RoutingKey: RoutingKeyDescribe, Body: mustJSON(t, map[string]any{"instance": inst.Domain, "sharing_id": "nope"})}))
}

// A copy made in Drive keeps the externalId of its source until the service
// takes it in: it is marked as a copy until then.
func TestACopyIsMarkedUntilTheServiceTakesItIn(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Docs"}
	asOf := time.Now().UTC().Add(-time.Minute)
	source, err := Ensure(inst, b, &Item{ExternalID: "doc-source", Name: "Plan.docs-note", Role: "owner", AsOf: asOf}, nil)
	require.NoError(t, err)

	copied, err := vfs.CreateFileDocCopy(source, "", "Plan (copy).docs-note")
	require.NoError(t, err)
	require.NoError(t, inst.VFS().CopyFile(source, copied))
	assert.Equal(t, "doc-source", copied.Metadata[ExternalIDKey])
	assert.Equal(t, source.ID(), copied.Metadata[vfs.MetadataExternalCopyOf])
	plain, err := vfs.CreateFileDocCopy(&vfs.FileDoc{DocName: "a.txt", Metadata: vfs.Metadata{}}, "", "")
	require.NoError(t, err)
	assert.NotContains(t, plain.Metadata, vfs.MetadataExternalCopyOf, "only a pointer is marked")

	// The source made again after its copy: the lookup by externalId must not
	// depend on the order of the ids
	require.NoError(t, inst.VFS().DestroyFile(source))
	source, err = Ensure(inst, b, &Item{ExternalID: "doc-source", Name: "Plan.docs-note", Role: "owner", AsOf: asOf}, nil)
	require.NoError(t, err)
	found, err := FindByExternalID(inst, "doc-source")
	require.NoError(t, err)
	require.NotNil(t, found)
	assert.Equal(t, source.ID(), found.ID(), "the copy is not the pointer of its source")

	// A sync read after the copy keeps the source and leaves the copy alone
	time.Sleep(10 * time.Millisecond)
	sync := Item{Op: OpSync, Instance: inst.Domain, Scope: ScopePersonal, AsOf: time.Now().UTC(), Wanted: []Wanted{{ExternalID: "doc-source", Name: "Plan.docs-note", Role: "owner"}}}
	_, err = Apply(b, &sync)
	require.NoError(t, err)
	_, err = inst.VFS().FileByID(copied.ID())
	require.NoError(t, err, "the copy is still there")
	_, err = inst.VFS().FileByID(source.ID())
	require.NoError(t, err)

	_, err = Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "doc-copy", FileID: copied.ID(), Name: "Plan (copy).docs-note", Role: "owner", AsOf: time.Now().UTC()})
	require.NoError(t, err)
	taken, err := inst.VFS().FileByID(copied.ID())
	require.NoError(t, err)
	assert.Equal(t, "doc-copy", taken.Metadata[ExternalIDKey])
	assert.NotContains(t, taken.Metadata, vfs.MetadataExternalCopyOf)
	src, err := inst.VFS().FileByID(source.ID())
	require.NoError(t, err)
	assert.Equal(t, "doc-source", src.Metadata[ExternalIDKey], "the source is not touched")
}
