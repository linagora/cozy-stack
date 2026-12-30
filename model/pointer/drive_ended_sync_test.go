package pointer

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/client/auth"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/stretchr/testify/require"
)

// endedTeam is a drive /Team of Alice, with Plan in it and Notes in its
// folder Sub, that she revoked. A drive with a reference stays, revoked.
func endedTeam(t *testing.T, inst *instance.Instance, ref *sharing.Reference) *sharing.Sharing {
	t.Helper()
	root, err := vfs.MkdirAll(inst.VFS(), "/Team")
	require.NoError(t, err)
	sub, err := vfs.Mkdir(inst.VFS(), "/Team/Sub", nil)
	require.NoError(t, err)
	s := teamDrive(t, inst, root.ID(), bobReady, erinReady)
	s.Reference = ref
	for i := range s.Credentials {
		s.Credentials[i].AccessToken = &auth.AccessToken{}
	}
	require.NoError(t, couchdb.UpdateDoc(inst, s))
	pointerFile(t, inst, root.ID(), "Plan.docs-note", "plan")
	pointerFile(t, inst, sub.ID(), "Notes.docs-note", "notes")
	require.NoError(t, s.Revoke(inst))
	return s
}

// Alice revokes her drive, and a sync of her personal pointers, read by the
// side service before it learned the drive ended, comes in: the documents of
// the drive are not in it yet. The pointers under the former root stay, for
// the side service gives the documents back to her once it reads ended. The
// others not wanted go, and a remove still removes.
func TestASyncReadBeforeTheEndOfADriveKeepsItsPointers(t *testing.T) {
	for name, ref := range map[string]*sharing.Reference{
		"deleted":               nil,
		"kept by its reference": {Source: "twake-space", ID: "team", Revision: 1},
	} {
		t.Run(name, func(t *testing.T) {
			inst := pointerInstance(t)
			withPointerSenders(t)
			other, err := vfs.Mkdir(inst.VFS(), "/Other", nil)
			require.NoError(t, err)
			pointerFile(t, inst, other.ID(), "Gone.docs-note", "gone")
			s := endedTeam(t, inst, ref)
			if kept, err := sharing.FindSharing(inst, s.SID); ref != nil {
				require.NoError(t, err)
				require.False(t, kept.Active)
				// Its state is still dated at the read, as before the mark.
				asked := time.Now().UTC()
				states, err := describeOf(t, inst, s.SID)
				require.NoError(t, err)
				require.True(t, states[0].Ended)
				require.False(t, states[0].At.Before(asked))
			}

			syncedAt := time.Now().UTC()
			require.NoError(t, deliver(batchOf(syncOf(inst, syncedAt))))
			require.Len(t, pointersOf(t, inst, "plan"), 1, "the pointer of the ended drive stays")
			require.Len(t, pointersOf(t, inst, "notes"), 1, "in a folder of the root too")
			require.Empty(t, pointersOf(t, inst, "gone"), "out of the root, it goes")

			require.NoError(t, deliver(batchOf(commandOf(inst, OpRemove, "plan", syncedAt.Add(time.Second), ""))))
			require.Empty(t, pointersOf(t, inst, "plan"))
		})
	}
}

// The deletion of a drive keeps the time it ended as it became inactive: the
// end already told does not move.
func TestTheDeletionOfADriveKeepsTheTimeItEnded(t *testing.T) {
	inst := pointerInstance(t)
	withPointerSenders(t)
	s, _ := ownedDrive(t, inst)
	ended := time.Now().Add(-time.Hour).UTC()
	require.NoError(t, writeDriveEnded(inst, s, ended))
	require.NoError(t, writeDriveEnded(inst, s, time.Time{}))
	kept, err := readAsOf(inst, driveEndedID(s.SID))
	require.NoError(t, err)
	require.True(t, kept.Equal(ended))

	other := &sharing.Sharing{SID: "never-ended", Owner: true, Drive: true}
	before := time.Now().UTC()
	require.NoError(t, writeDriveEnded(inst, other, time.Time{}))
	first, err := readAsOf(inst, driveEndedID(other.SID))
	require.NoError(t, err)
	require.False(t, first.Before(before), "without a time kept, now")
}

// Two days after the end, or with a mark kept before the root was, a sync
// removes them as before.
func TestASyncRemovesThePointersOfADriveEndedLongAgo(t *testing.T) {
	for name, change := range map[string]func(*couchdb.JSONDoc){
		"ended two days ago": func(doc *couchdb.JSONDoc) {
			doc.M["asOf"] = time.Now().Add(-endedGrace - time.Minute).UTC().Format(time.RFC3339Nano)
		},
		"a mark without its root": func(doc *couchdb.JSONDoc) { delete(doc.M, "root") },
	} {
		t.Run(name, func(t *testing.T) {
			inst := pointerInstance(t)
			withPointerSenders(t)
			s := endedTeam(t, inst, nil)
			doc, err := readSyncDoc(inst, driveEndedID(s.SID))
			require.NoError(t, err)
			require.NotNil(t, doc)
			require.NotEmpty(t, doc.M["root"])
			change(doc)
			doc.Type = consts.PointerSyncs
			require.NoError(t, couchdb.UpdateDoc(inst, doc))

			require.NoError(t, deliver(batchOf(syncOf(inst, time.Now().UTC()))))
			require.Empty(t, pointersOf(t, inst, "plan"))
			require.Empty(t, pointersOf(t, inst, "notes"))
		})
	}
}
