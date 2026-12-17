package pointer

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

func TestValidateDriveDestination(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	owner := testutils.NewSetup(t, t.Name()).GetTestInstance()
	alias := "alias." + owner.Domain
	recipient := testutils.NewSetup(t, t.Name()+"Recipient").GetTestInstance(&lifecycle.Options{DomainAliases: []string{alias}})
	fs := owner.VFS()
	mkdir := func(p string) *vfs.DirDoc {
		t.Helper()
		dir, err := vfs.Mkdir(fs, p, nil)
		require.NoError(t, err)
		return dir
	}
	parent := mkdir("/parent")
	root := mkdir("/parent/team")
	plain := mkdir("/parent/team/plain")
	inner := mkdir("/parent/team/inner")
	deep := mkdir("/parent/team/inner/deep")
	sibling := mkdir("/parent/team-other")

	member := sharing.Member{Status: sharing.MemberStatusReady, Instance: "https://" + recipient.Domain}
	makeDrive := func(dir *vfs.DirDoc, m sharing.Member) *sharing.Sharing {
		t.Helper()
		s := &sharing.Sharing{Owner: true, Active: true, Drive: true,
			Members: []sharing.Member{{Status: sharing.MemberStatusOwner, Instance: "https://" + owner.Domain}, m},
			Rules: []sharing.Rule{{Title: "Folder", DocType: consts.Files, Values: []string{dir.ID()}},
				{Title: "Related", DocType: "io.cozy.notes", Values: []string{"note"}}},
		}
		_, err := s.Create(owner)
		require.NoError(t, err)
		return s
	}
	outer := makeDrive(root, member)
	other := makeDrive(sibling, member)
	aliasMember := member
	aliasMember.Instance = "https://" + alias
	nested := makeDrive(inner, aliasMember)
	validate := func(dirID string) error {
		return ValidateDriveDestination(owner, recipient, outer.ID(), root.ID(), dirID)
	}
	editDrive := func(t *testing.T, drive *sharing.Sharing) *sharing.Sharing {
		t.Helper()
		edited := drive.Clone().(*sharing.Sharing)
		t.Cleanup(func() {
			if drive.Rev() != edited.Rev() {
				drive.SetRev(edited.Rev())
				require.NoError(t, couchdb.UpdateDoc(owner, drive))
			}
		})
		return edited
	}

	t.Run("exact active directory drive", func(t *testing.T) {
		require.NoError(t, validate(root.ID()))
		require.NoError(t, validate(plain.ID()))
		require.NoError(t, validate(deep.ID()))
		require.ErrorIs(t, validate(parent.ID()), errInvalidDriveDestination)
		require.ErrorIs(t, validate(sibling.ID()), errInvalidDriveDestination)
		require.ErrorIs(t, ValidateDriveDestination(owner, recipient, other.ID(), root.ID(), plain.ID()), errInvalidDriveDestination)
		require.ErrorIs(t, ValidateDriveDestination(owner, recipient, outer.ID(), inner.ID(), deep.ID()), errInvalidDriveDestination)
		require.ErrorIs(t, ValidateDriveDestination(owner, nil, outer.ID(), root.ID(), plain.ID()), errInvalidDriveDestination)

		mirror := outer.Clone().(*sharing.Sharing)
		mirror.Owner = false
		mirror.SetRev("")
		require.NoError(t, couchdb.CreateNamedDocWithDB(recipient, mirror))
		require.ErrorIs(t, ValidateDriveDestination(recipient, owner, outer.ID(), root.ID(), plain.ID()), sharing.ErrInvalidSharing)
	})

	t.Run("read-only nested and revoked", func(t *testing.T) {
		outer := editDrive(t, outer)
		outer.Members[1].ReadOnly = true
		require.NoError(t, couchdb.UpdateDoc(owner, outer))
		require.ErrorIs(t, validate(plain.ID()), errDriveDestinationReadOnly)
		require.NoError(t, validate(deep.ID()), "an accepted nested drive grants write through the recipient's alias")

		combined := mkdir("/parent/team/combined")
		makeDrive(combined, member)
		makeDrive(combined, outer.Members[1])
		require.NoError(t, validate(combined.ID()), "the later read-only grant cannot remove write access")

		classic := mkdir("/parent/team/classic")
		share := &sharing.Sharing{Owner: true, Active: true, Members: []sharing.Member{outer.Members[0], member},
			Rules: []sharing.Rule{{Title: "Classic", DocType: consts.Files, Values: []string{classic.ID()}, Add: sharing.ActionRuleSync}}}
		_, err := share.Create(owner)
		require.NoError(t, err)
		require.False(t, share.ReadOnlyRules())
		require.ErrorIs(t, ValidateDriveDestination(owner, recipient, share.ID(), classic.ID(), classic.ID()), sharing.ErrInvalidSharing)
		leaf := mkdir("/parent/team/classic/leaf")
		resolver := sharing.NewAccessResolver(owner)
		checkPlacement := func(writable bool) {
			t.Helper()
			access, err := resolver.ResolveForRecipient(leaf.ID(), recipient)
			require.NoError(t, err)
			require.Equal(t, writable, access.CanWrite)
			if writable {
				require.NoError(t, validate(leaf.ID()))
			} else {
				require.ErrorIs(t, validate(leaf.ID()), errDriveDestinationReadOnly)
			}
		}
		checkPlacement(true)
		require.NoError(t, validate(classic.ID()))
		local := mkdir("/parent/team/local")
		share.Rules = append(share.Rules, sharing.Rule{Local: true, DocType: consts.Files, Values: []string{local.ID()}})
		require.NoError(t, couchdb.UpdateDoc(owner, share))
		local.AddReferencedBy(share.DocReference())
		require.NoError(t, couchdb.UpdateDoc(owner, local))
		require.ErrorIs(t, validate(local.ID()), errDriveDestinationReadOnly, "a local rule is not shared with the recipient")
		require.ErrorIs(t, validate(plain.ID()), errDriveDestinationReadOnly)
		share.Members[1].ReadOnly = true
		require.NoError(t, couchdb.UpdateDoc(owner, share))
		checkPlacement(false)
		share.Members[1] = member
		share.Members[1].Status = sharing.MemberStatusRevoked
		require.NoError(t, couchdb.UpdateDoc(owner, share))
		checkPlacement(false)
		share.Members[1] = member
		require.NoError(t, couchdb.UpdateDoc(owner, share))

		outer.Members[1].Status = sharing.MemberStatusRevoked
		require.NoError(t, couchdb.UpdateDoc(owner, outer))
		require.ErrorIs(t, validate(leaf.ID()), sharing.ErrMemberNotFound, "classic access cannot replace drive membership")
		require.ErrorIs(t, validate(deep.ID()), sharing.ErrMemberNotFound, "the nested drive cannot substitute for the named drive")
		require.NoError(t, ValidateDriveDestination(owner, recipient, nested.ID(), inner.ID(), deep.ID()))

		outer.Members[1] = member
		require.NoError(t, couchdb.UpdateDoc(owner, outer))
		nested := editDrive(t, nested)
		nested.Members[1].ReadOnly = true
		require.NoError(t, couchdb.UpdateDoc(owner, nested))
		require.NoError(t, ValidateDriveDestination(owner, recipient, nested.ID(), inner.ID(), deep.ID()),
			"an enclosing drive grants write to a member of the named drive")
	})

	t.Run("nested lookups are needed only for a read-only named drive", func(t *testing.T) {
		broken := mkdir("/parent/team/broken")
		badDoc := &couchdb.JSONDoc{Type: consts.Sharings, M: map[string]interface{}{"members": true}}
		require.NoError(t, couchdb.CreateDoc(owner, badDoc))
		broken.AddReferencedBy(couchdb.DocReference{Type: consts.Sharings, ID: badDoc.ID()})
		require.NoError(t, couchdb.UpdateDoc(owner, broken))

		ambiguous := mkdir("/parent/team/ambiguous")
		writable := mkdir("/parent/team/ambiguous/writable")
		ambiguousDrive := makeDrive(ambiguous, member)
		ambiguousDrive.Members = append(ambiguousDrive.Members, aliasMember)
		require.NoError(t, couchdb.UpdateDoc(owner, ambiguousDrive))
		makeDrive(writable, member)

		require.NoError(t, validate(broken.ID()))
		require.NoError(t, validate(writable.ID()))
		outer := editDrive(t, outer)
		outer.Members[1].ReadOnly = true
		require.NoError(t, couchdb.UpdateDoc(owner, outer))
		var decodeErr *json.UnmarshalTypeError
		require.ErrorAs(t, validate(broken.ID()), &decodeErr)
		require.ErrorIs(t, validate(writable.ID()), sharing.ErrInvalidSharing,
			"an ambiguous nested member still fails even after a nested write grant")
	})

	t.Run("ignores invalid and stale nested references", func(t *testing.T) {
		stale := mkdir("/parent/team/stale")
		deleted := makeDrive(stale, member)
		require.NoError(t, couchdb.DeleteDoc(owner, deleted))
		stale, err := fs.DirByID(stale.ID())
		require.NoError(t, err)
		require.Contains(t, stale.ReferencedBy, deleted.DocReference())
		stale.AddReferencedBy(
			couchdb.DocReference{Type: consts.Sharings},
			couchdb.DocReference{Type: consts.Sharings, ID: "_invalid"},
			couchdb.DocReference{Type: consts.Sharings, ID: "missing"},
		)
		require.NoError(t, couchdb.UpdateDoc(owner, stale))
		outer := editDrive(t, outer)
		outer.Members[1].ReadOnly = true
		require.NoError(t, couchdb.UpdateDoc(owner, outer))
		require.ErrorIs(t, validate(stale.ID()), errDriveDestinationReadOnly)
	})

	t.Run("misplaced nested references", func(t *testing.T) {
		misplaced := mkdir("/parent/team/misplaced")
		nestedRoot := mkdir("/parent/team/misplaced/root")
		leaf := mkdir("/parent/team/misplaced/root/leaf")
		drive := makeDrive(nestedRoot, member)
		misplaced.AddReferencedBy(other.DocReference(), drive.DocReference())
		leaf.AddReferencedBy(drive.DocReference())
		require.NoError(t, couchdb.UpdateDoc(owner, misplaced))
		require.NoError(t, couchdb.UpdateDoc(owner, leaf))

		outer := editDrive(t, outer)
		outer.Members[1].ReadOnly = true
		require.NoError(t, couchdb.UpdateDoc(owner, outer))
		require.ErrorIs(t, validate(misplaced.ID()), errDriveDestinationReadOnly)
		require.NoError(t, validate(leaf.ID()), "only the reference on the actual root counts")
	})

	t.Run("ambiguous matching and malformed or inactive drive", func(t *testing.T) {
		outer := editDrive(t, outer)
		outer.Members = append(outer.Members, aliasMember)
		require.NoError(t, couchdb.UpdateDoc(owner, outer))
		require.ErrorIs(t, validate(plain.ID()), sharing.ErrInvalidSharing)
		outer.Members = outer.Members[:2]

		outer.Active = false
		require.NoError(t, couchdb.UpdateDoc(owner, outer))
		require.ErrorIs(t, validate(plain.ID()), sharing.ErrInvalidSharing)
		outer.Active = true

		outer.DriveRootType = sharing.DriveRootTypeFile
		require.NoError(t, couchdb.UpdateDoc(owner, outer))
		require.ErrorIs(t, validate(plain.ID()), errInvalidDriveDestination)
		outer.DriveRootType = ""

		outer.Rules[0].Values = []string{root.ID(), sibling.ID()}
		require.NoError(t, couchdb.UpdateDoc(owner, outer))
		require.ErrorIs(t, validate(plain.ID()), errInvalidDriveDestination)
	})

	t.Run("active drive without a root reference", func(t *testing.T) {
		unreferenced := mkdir("/unreferenced")
		drive := makeDrive(unreferenced, member)
		require.NoError(t, ValidateDriveDestination(owner, recipient, drive.ID(), unreferenced.ID(), unreferenced.ID()))
		require.NoError(t, drive.RemoveReferenceForSharing(owner, drive.FirstFilesRule()))
		require.ErrorIs(t, ValidateDriveDestination(owner, recipient, drive.ID(), unreferenced.ID(), unreferenced.ID()), errInvalidDriveDestination)
	})

	t.Run("directory tree must still exist and be live", func(t *testing.T) {
		file := &vfs.FileDoc{Type: consts.FileType, DocName: "file", DirID: root.ID()}
		require.NoError(t, couchdb.CreateDoc(owner, file))
		require.ErrorIs(t, validate(file.ID()), os.ErrNotExist)

		gone := mkdir("/parent/team/gone")
		orphan := mkdir("/parent/team/gone/orphan")
		require.NoError(t, couchdb.DeleteDoc(owner, gone))
		require.ErrorIs(t, validate(gone.ID()), os.ErrNotExist)
		require.ErrorIs(t, validate(orphan.ID()), vfs.ErrParentDoesNotExist)

		inconsistent := mkdir("/parent/team/inconsistent")
		inconsistent.DirID = sibling.ID()
		require.NoError(t, couchdb.UpdateDoc(owner, inconsistent))
		require.ErrorIs(t, validate(inconsistent.ID()), vfs.ErrIllegalPath)

		deletedParent := mkdir("/deleted-parent")
		liveRoot := mkdir("/deleted-parent/drive")
		liveChild := mkdir("/deleted-parent/drive/child")
		liveDrive := makeDrive(liveRoot, member)
		require.NoError(t, ValidateDriveDestination(owner, recipient, liveDrive.ID(), liveRoot.ID(), liveChild.ID()))
		require.NoError(t, couchdb.DeleteDoc(owner, deletedParent))
		require.ErrorIs(t, ValidateDriveDestination(owner, recipient, liveDrive.ID(), liveRoot.ID(), liveChild.ID()), vfs.ErrParentDoesNotExist)
		require.ErrorIs(t, ValidateDriveDestination(owner, recipient, liveDrive.ID(), liveRoot.ID(), liveRoot.ID()), vfs.ErrParentDoesNotExist)

		loop := mkdir("/parent/team/loop")
		loop.DirID = loop.ID()
		require.NoError(t, couchdb.UpdateDoc(owner, loop))
		require.ErrorIs(t, validate(loop.ID()), vfs.ErrIllegalPath)

		trashParent := mkdir("/to-trash")
		trashRoot := mkdir("/to-trash/drive")
		trashChild := mkdir("/to-trash/drive/child")
		_, err := vfs.TrashDir(fs, trashParent)
		require.NoError(t, err)
		// TrashDir revokes existing drives. Model a stale active sharing
		// so that the live ancestry check itself must reject the destination.
		trashDrive := makeDrive(trashRoot, member)
		require.ErrorIs(t, ValidateDriveDestination(owner, recipient, trashDrive.ID(), trashRoot.ID(), trashChild.ID()), sharing.ErrTrashedFile)
	})
}
