package pointer

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/messaging"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
)

// RoutingKeyDriveState is the type of the event that answers a describe.
const RoutingKeyDriveState = "com.twake.drive.sharing.drive.state.v1"

// isDriveCommand matches the commands a side service sends on the pointers of
// a document in the shared drives the instance owns: a rename or a new role
// (an ensure with onlyIfExists: a drive pointer is placed by a person), a
// trash, a restore or a remove.
func isDriveCommand(it *BatchItem) bool {
	switch it.Op {
	case OpEnsure:
		if !it.OnlyIfExists {
			return false
		}
	case OpTrash, OpRestore, OpRemove:
	default:
		return false
	}
	return it.Scope == ScopeDrive && it.FileID == "" && it.DirID == "" && it.MemberHost == "" &&
		it.FallbackDestination == nil && it.Proof == "" && len(it.Wanted) == 0 && validRole(it.Role) &&
		len(it.DocExternalID) <= maxExternalID
}

// applyDrive applies a command on every pointer of the document in the shared
// drives the instance owns. A command older than the last one applied to a
// pointer changes nothing to it.
func (r *batchRun) applyDrive(inst *instance.Instance, b *Batch, it *BatchItem) error {
	if _, err := r.pointerApp(inst, b.Mime); err != nil {
		return err
	}
	mu := config.Lock().LongOperation(inst, "pointers")
	if err := mu.Lock(); err != nil {
		return err
	}
	defer mu.Unlock()

	resolver, err := r.resolver(inst)
	if err != nil {
		return err
	}
	files, err := resolver.DrivePointers(b.Mime, it.DocExternalID)
	if err != nil {
		return err
	}
	for _, file := range files {
		if file.Pointer.AsOf.After(it.AsOf) {
			continue
		}
		if file.Trashed && it.Op == OpRestore {
			if trashedWithItsFolder(file) {
				continue
			}
			if at, err := resolver.trashedAt(file); err != nil {
				return err
			} else if at.After(it.AsOf) {
				continue
			}
			// The trace says where it comes from, not where its path leads now:
			// another drive may hold that path. It stays in the trash then.
			if back, err := restoresIntoItsDrive(inst, resolver, file); err != nil {
				return err
			} else if !back {
				continue
			}
		}
		switch it.Op {
		case OpEnsure:
			if !file.Trashed {
				err = updatePointer(inst, b, it, file)
			}
		case OpTrash, OpRestore:
			trashed := it.Op == OpTrash
			err = updatePointer(inst, b, &BatchItem{Op: OpEnsure, DocExternalID: it.DocExternalID, Name: vfs.StripConflictSuffix(file.DocName),
				Role: file.Pointer.Role, Trashed: &trashed, AsOf: it.AsOf}, file)
		case OpRemove:
			// In the trash too: a pointer restored later would show the title again.
			err = removePointer(inst, file)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// restoresIntoItsDrive tells if the folder a restore would put the pointer
// in is only in drives it was trashed from.
func restoresIntoItsDrive(inst *instance.Instance, resolver *ScopeResolver, file *vfs.FileDoc) (bool, error) {
	destination, err := restoreDestination(inst.VFS(), file)
	if err != nil || destination == "" {
		return false, err
	}
	trace, err := resolver.trashTrace(file)
	if err != nil {
		return false, err
	}
	origin := resolver.trashDrives(trace)
	for name := destination; ; name = path.Dir(name) {
		dir, err := inst.VFS().DirByPath(name)
		if errors.Is(err, os.ErrNotExist) && name != "/" {
			continue
		}
		if err != nil {
			return false, err
		}
		drives, err := resolver.roots.DriveIDsContaining(dir.ID())
		if err != nil {
			return false, nil
		}
		// Every drive of the destination is one it was trashed from: a
		// restore never makes it visible in another one.
		return len(drives) > 0 && !slices.ContainsFunc(drives, func(id string) bool { return !slices.Contains(origin, id) }), nil
	}
}

type describeRequest struct {
	Instance  string `json:"instance"`
	SharingID string `json:"sharing_id"`
}

type driveState struct {
	SharingID string        `json:"sharing_id"`
	Instance  string        `json:"instance"`
	Name      string        `json:"name"`
	FileIDs   []string      `json:"file_ids"`
	RootType  string        `json:"root_type"`
	Members   []driveMember `json:"members"`
	// Ended is set for a drive its owner revoked: it has no member left.
	Ended bool `json:"ended,omitempty"`
	// Owner is set on an ended drive of a person: she keeps the documents
	// that were in it. Out of the members, as a list with her alone reads as
	// a live drive.
	Owner *driveMember `json:"owner,omitempty"`
	// OrgDrive is set for a drive an organization owns, not a person.
	OrgDrive bool      `json:"org_drive"`
	At       time.Time `json:"at"`
}

type driveMember struct {
	Member   string `json:"member"`
	Email    string `json:"email,omitempty"`
	ReadOnly bool   `json:"read_only"`
	Status   string `json:"status"`
}

// describeDrive publishes the state of a shared drive its owner holds: its
// members and their roles, for the side service that gives them the documents
// of the drive. A drive the instance does not own, or that holds no pointer of
// the types of the sender (unless the events of every drive are on), publishes nothing. Only the members who see the
// drive are named by their e-mail.
func describeDrive(ctx context.Context, pub messaging.Publisher, sender config.PointerSender, body []byte) error {
	var req describeRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return describeMalformed("%s", err)
	}
	req.Instance = strings.TrimSpace(req.Instance)
	req.SharingID = strings.TrimSpace(req.SharingID)
	if req.Instance == "" || req.SharingID == "" || strings.HasPrefix(req.SharingID, "_") {
		return describeMalformed("missing instance or sharing_id")
	}
	inst, err := lifecycle.GetInstance(req.Instance)
	if errors.Is(err, instance.ErrNotFound) || errors.Is(err, instance.ErrIllegalDomain) {
		return describeMalformed("unknown instance")
	}
	if err != nil {
		return err
	}
	if inst.Blocked || inst.Deleting || inst.Moved {
		return describeMalformed("blocked, moved or deleted instance")
	}
	// Taken before the read: a change made meanwhile is newer than the state.
	at := time.Now().UTC()
	s, err := sharing.FindSharing(inst, req.SharingID)
	if couchdb.IsNotFoundError(err) {
		// Only the owner keeps when a drive it deleted ended.
		ended, err := readAsOf(inst, driveEndedID(req.SharingID))
		if err != nil {
			return err
		}
		if ended.IsZero() {
			return describeMalformed("no sharing %s", req.SharingID)
		}
		return publishDriveEnded(ctx, pub, inst, nil, req.SharingID, ended)
	}
	if err != nil {
		return err
	}
	if !s.Drive || !s.Owner {
		return describeMalformed("%s is no drive the instance owns", req.SharingID)
	}
	if !s.Active {
		return publishDriveEnded(ctx, pub, inst, s, s.SID, at)
	}
	// With the events of every drive on, any sender is told the drives
	// without its pointers.
	holds := followsEveryDrive()
	if !holds {
		resolver, err := NewScopeResolver(inst)
		if err != nil {
			return err
		}
		for _, mime := range sender.Mimes {
			if holds, err = resolver.DriveHolds(s, mime); err != nil {
				return err
			} else if holds {
				break
			}
		}
	}
	if !holds {
		return describeMalformed("%s holds no pointer of the sender", req.SharingID)
	}
	limit := sharing.MaxMembersPerSharing(inst)
	if limit <= 0 {
		return describeMalformed("invalid member limit %d", limit)
	}
	members, truncated := driveStateMembers(inst, s.Members, limit)
	if truncated {
		// Docs and Grist would revoke access for everyone missing from a v1 state.
		return describeMalformed("drive %s exceeds the member limit of %d", s.SID, limit)
	}
	event, err := rabbitmq.NewActivityRequest(inst.ContextName, RoutingKeyDriveState, inst.OrgID, stateOfDrive(inst, s, members, at))
	if err != nil {
		return err
	}
	return pub.Publish(ctx, event)
}

// stateOfDrive is the state of a drive its owner holds, with its members, as
// the describe and the creation of a drive tell it.
func stateOfDrive(inst *instance.Instance, s *sharing.Sharing, members []driveMember, at time.Time) driveState {
	state := driveState{SharingID: s.SID, Instance: inst.Domain, Name: s.Description, FileIDs: []string{},
		RootType: s.NormalizedDriveRootType(), Members: members, OrgDrive: inst.IsOrganizationInstance(), At: at}
	if rule := s.FirstFilesRule(); rule != nil {
		state.FileIDs = rule.Values
	}
	return state
}

func driveStateMembers(inst *instance.Instance, members []sharing.Member, limit int) (list []driveMember, truncated bool) {
	list = make([]driveMember, 0, min(limit, len(members)))
	for i, m := range members {
		// The owner of a drive of an organization is the organization, not a person.
		if i == 0 && inst.IsOrganizationInstance() {
			continue
		}
		// A member who sees the drive has an instance: without one, the state
		// would not read.
		if m.OutOfDriveLists() {
			continue
		}
		member := driveMember{Member: m.Instance, ReadOnly: m.ReadOnly, Status: m.Status}
		if seen := m.Status == sharing.MemberStatusReady || m.Status == sharing.MemberStatusOwner; seen {
			member.Email = m.Email
			if i == 0 && member.Email == "" {
				member.Email, _ = inst.SettingsEMail()
			}
		}
		if len(list) == limit {
			return list, true
		}
		list = append(list, member)
	}
	return list, false
}

// publishDriveEnded tells the side services that a drive its owner revoked
// has no member left, as of the time it ended: a state read before is older.
// The drive s is nil once deleted.
func publishDriveEnded(ctx context.Context, pub messaging.Publisher, inst *instance.Instance, s *sharing.Sharing, sid string, at time.Time) error {
	state := driveState{SharingID: sid, Instance: inst.Domain, FileIDs: []string{}, Members: []driveMember{}, Ended: true,
		OrgDrive: inst.IsOrganizationInstance(), At: at}
	if !state.OrgDrive {
		owner := driveMember{Member: inst.PageURL("", nil), Status: sharing.MemberStatusOwner}
		// The email the live states told, by which the side services know her.
		if s != nil && len(s.Members) > 0 {
			owner.Email = s.Members[0].Email
		}
		if owner.Email == "" {
			owner.Email, _ = inst.SettingsEMail()
		}
		owner.Email = cmp.Or(owner.Email, inst.Email)
		state.Owner = &owner
	}
	event, err := rabbitmq.NewActivityRequest(inst.ContextName, RoutingKeyDriveState, inst.OrgID, state)
	if err != nil {
		return err
	}
	return pub.Publish(ctx, event)
}

func driveEndedID(sid string) string { return "drive-ended:" + sid }

// writeDriveEnded keeps, as a drive of the owner becomes inactive and before
// she deletes it, when it ended and its root: a side service that asks for
// its state later learns it ended, and a sync read before leaves the pointers
// of the root. A zero time keeps the time kept, or now when there is none.
func writeDriveEnded(inst *instance.Instance, s *sharing.Sharing, at time.Time) error {
	if len(config.GetConfig().PointerSenders) == 0 {
		return nil
	}
	if at.IsZero() {
		kept, err := readAsOf(inst, driveEndedID(s.SID))
		if err != nil {
			return err
		}
		at = cmp.Or(kept, time.Now().UTC())
	}
	if _, err := writeAsOf(inst, driveEndedID(s.SID), at); err != nil {
		return err
	}
	rule := s.FirstFilesRule()
	if rule == nil || len(rule.Values) == 0 {
		return nil
	}
	doc, err := readSyncDoc(inst, driveEndedID(s.SID))
	if err != nil || doc == nil || doc.M["root"] == rule.Values[0] {
		return err
	}
	doc.Type = consts.PointerSyncs
	doc.M["root"] = rule.Values[0]
	return couchdb.UpdateDoc(inst, doc)
}

// endedGrace is how long the pointers under the root of a drive that ended
// stay out of the removals of a sync. The side service learns the end at its
// night pass, about a day after it for a drive ended just after the pass, and
// the sync of that pass can come just after one day, or a pass be missed. A
// pointer kept a day more costs nothing; removed too early, its file moves.
const endedGrace = 48 * time.Hour

// endedRoots returns the paths of the roots of the drives of the instance
// that ended less than endedGrace before asOf, or after it. A mark kept
// without its root covers nothing.
func endedRoots(inst *instance.Instance, asOf time.Time) ([]string, error) {
	prefix := driveEndedID("")
	var roots []string
	for start := prefix; ; {
		var docs []couchdb.JSONDoc
		req := &couchdb.AllDocsRequest{StartKey: start, EndKey: prefix + "\uffff", Limit: tombstonePage}
		err := couchdb.GetAllDocs(inst, consts.PointerSyncs, req, &docs)
		if couchdb.IsNoDatabaseError(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		for i := range docs {
			root, _ := docs[i].M["root"].(string)
			if !strings.HasPrefix(docs[i].ID(), prefix) || root == "" || asOfOf(&docs[i]).Before(asOf.Add(-endedGrace)) {
				continue
			}
			dir, err := inst.VFS().DirByID(root)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			roots = append(roots, dir.Fullpath)
		}
		if len(docs) < tombstonePage {
			return roots, nil
		}
		start = docs[len(docs)-1].ID() + "\x00"
	}
}

// underEndedRoot tells if the file is under one of the roots.
func underEndedRoot(inst *instance.Instance, f *vfs.FileDoc, roots []string) (bool, error) {
	if len(roots) == 0 {
		return false, nil
	}
	dir, err := inst.VFS().DirByID(f.DirID)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(roots, func(root string) bool {
		return dir.Fullpath == root || strings.HasPrefix(dir.Fullpath, root+"/")
	}), nil
}

func describeMalformed(format string, args ...any) error {
	return fmt.Errorf("%s: %w: %s", RoutingKeyDescribe, rabbitmq.ErrMalformed, fmt.Sprintf(format, args...))
}
