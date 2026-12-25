package pointer

import (
	"slices"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/app"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/gofrs/uuid/v5"
)

var memberEventTypes = map[sharing.MemberChange]string{
	sharing.MemberAdded:   rabbitmq.RoutingKeyDriveMemberAdded,
	sharing.MemberUpdated: rabbitmq.RoutingKeyDriveMemberUpdated,
	sharing.MemberRemoved: rabbitmq.RoutingKeyDriveMemberRemoved,
}

func init() {
	sharing.OnDriveMemberChange = memberChanged
	sharing.DriveHoldsPointers = driveHoldsPointers
	sharing.WriteDriveEnded = writeDriveEnded
	sharing.OnDriveCreated = driveCreated
	sharing.OnDriveRemoved = driveRemoved
	sharing.OnDriveRenamed = driveRenamed
	vfs.OnDestroyed = drivesDestroyed
	vfs.OnTrashed = driveTrashed
	vfs.OnRestored = driveRestored
}

// memberData is the data of a com.twake.drive.sharing.member event, as the
// side service of Docs reads it.
type memberData struct {
	SharingID string `json:"sharing_id"`
	Instance  string `json:"instance"`
	Owner     bool   `json:"owner"`
	Drive     bool   `json:"drive"`
	// Member is the URL of the instance of the member, absent before she
	// accepts.
	Member   string `json:"member,omitempty"`
	Email    string `json:"email,omitempty"`
	ReadOnly bool   `json:"read_only"`
	Status   string `json:"status"`
}

// memberChanged pushes the job that publishes the change of a member of a
// shared drive: the side service gives its members the documents of the
// drive.
func memberChanged(inst *instance.Instance, s *sharing.Sharing, change sharing.MemberChange, m sharing.Member, traced, at time.Time) {
	log := inst.Logger().WithNamespace("pointer")
	// Named by neither, nobody could tell whose event it is.
	if m.Instance == "" && m.Email == "" {
		return
	}
	// The ID a trace of the change would send it again under, if the change
	// took a right away.
	id := memberEventID(s.SID, &m, change, traced)
	data := memberDataOf(inst, s, m)
	msg := &eventMessage{ID: id, Type: memberEventTypes[change], Time: at, Member: &data}
	raw, err := job.NewMessage(msg)
	if err == nil {
		_, err = job.System().PushJob(inst, &job.JobRequest{WorkerType: WorkerEvents, Message: raw})
	}
	if err != nil {
		// The member stays out of the logs: only the drive is named.
		log.Errorf("Cannot push the %s event of drive %s: %s", change, s.SID, err)
	}
}

func memberDataOf(inst *instance.Instance, s *sharing.Sharing, m sharing.Member) memberData {
	return memberData{
		SharingID: s.SID, Instance: inst.Domain, Owner: s.Owner, Drive: s.Drive,
		Member: m.Instance, Email: m.Email, ReadOnly: m.ReadOnly, Status: m.Status,
	}
}

// holdsPointersOfSenders tells if the drive holds a pointer of a mime type a
// side service may write, and a ready app of the instance declares.
func holdsPointersOfSenders(inst *instance.Instance, s *sharing.Sharing) (bool, error) {
	var resolver *ScopeResolver
	for _, sender := range config.GetConfig().PointerSenders {
		for _, mime := range sender.Mimes {
			mime, _ = vfs.ExtractMimeAndClass(mime)
			// The cheap gate first: no app of the type, no pointer to look for.
			declared, err := anAppDeclares(inst, mime)
			if err != nil {
				return false, err
			}
			if !declared {
				continue
			}
			if resolver == nil {
				var err error
				if resolver, err = NewScopeResolver(inst); err != nil {
					return false, err
				}
			}
			if holds, err := resolver.DriveHolds(s, mime); err != nil || holds {
				return holds, err
			}
		}
	}
	return false, nil
}

// anAppDeclares tells if a webapp of the instance declares the pointers of
// the mime type, whatever its state.
func anAppDeclares(inst *instance.Instance, mime string) (bool, error) {
	apps, err := app.ListWebappsForIntents(inst)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(apps, func(a *app.WebappManifest) bool { return a.DeclaresPointers(mime) }), nil
}

// driveHoldsPointers tells if the additions to the drive are published: it
// holds a pointer of a sender, or the events of every drive are on. The
// sharing reads it in the request, once per operation, for an addition to an
// active drive.
func driveHoldsPointers(inst *instance.Instance, s *sharing.Sharing) (bool, error) {
	if followsEveryDrive() {
		return true, nil
	}
	if len(config.GetConfig().PointerSenders) == 0 {
		return false, nil
	}
	return holdsPointersOfSenders(inst, s)
}

func memberRequest(inst *instance.Instance, msg *eventMessage) rabbitmq.PublishRequest {
	return driveRequest(inst, msg.ID, msg.Type, msg.Time, msg.Member)
}

func driveRequest(inst *instance.Instance, id, typ string, at time.Time, data any) rabbitmq.PublishRequest {
	return rabbitmq.ActivityRequest(inst.ContextName, rabbitmq.CloudEvent{
		ID:       id,
		Type:     typ,
		Time:     at,
		TwakeOrg: inst.OrgID,
		Data:     data,
	})
}

// followsEveryDrive tells if every shared drive is told, not only those that
// hold a pointer of a side service (pointers.drive_events).
func followsEveryDrive() bool {
	return config.GetConfig().PointerDriveEvents
}

// driveRemovedData is the data of the com.twake.drive.sharing.drive.removed,
// restored and destroyed events.
type driveRemovedData struct {
	SharingID string    `json:"sharing_id"`
	Instance  string    `json:"instance"`
	At        time.Time `json:"at"`
	// Reason tells a removal: revoked, the root stays with its owner, or
	// trashed, the root is in the trash or destroyed.
	Reason string `json:"reason,omitempty"`
}

const (
	reasonRevoked = "revoked"
	reasonTrashed = "trashed"
)

// driveRenamedData is the data of the com.twake.drive.sharing.drive.renamed
// event.
type driveRenamedData struct {
	SharingID string    `json:"sharing_id"`
	Instance  string    `json:"instance"`
	Name      string    `json:"name"`
	At        time.Time `json:"at"`
}

func driveRenamed(inst *instance.Instance, s *sharing.Sharing, at time.Time) {
	if !followsEveryDrive() || strings.TrimSpace(s.Description) == "" {
		return
	}
	pushDriveEvent(inst, s.SID, rabbitmq.RoutingKeyDriveRenamed, &eventMessage{Renamed: &driveRenamedData{SharingID: s.SID, Instance: inst.Domain, Name: s.Description, At: at}})
}

func driveCreated(inst *instance.Instance, s *sharing.Sharing, at time.Time) {
	if !followsEveryDrive() {
		return
	}
	// Every member, whatever the limit: the limit stops the additions, and a
	// side service takes the documents from a member missing from the list.
	members, _ := driveStateMembers(inst, s.Members, len(s.Members))
	state := stateOfDrive(inst, s, members, at)
	pushDriveEvent(inst, s.SID, rabbitmq.RoutingKeyDriveCreated, &eventMessage{Created: &state})
}

func driveRemoved(inst *instance.Instance, s *sharing.Sharing, at time.Time) {
	if !followsEveryDrive() {
		return
	}
	reason, state := reasonRevoked, rootRevoked
	if s.RevokedByTrash() {
		reason, state = reasonTrashed, rootTrashed
	}
	// Kept before the push: a destruction of the root comes right after this
	// when it is destroyed without going through the trash.
	if rule := s.FirstFilesRule(); rule != nil {
		for _, id := range rule.Values {
			others, err := keepRemovedRoot(inst, id, s.SID, state)
			if err != nil {
				inst.Logger().WithNamespace("pointer").
					Errorf("Cannot keep the root of drive %s, its destruction will not be told: %s", s.SID, err)
			}
			for _, other := range others {
				if removedDriveOf(inst, other, id) {
					pushDriveEvent(inst, other, rabbitmq.RoutingKeyDriveRemoved, &eventMessage{Removed: &driveRemovedData{SharingID: other, Instance: inst.Domain, At: at, Reason: reasonTrashed}})
				}
			}
		}
	}
	pushDriveEvent(inst, s.SID, rabbitmq.RoutingKeyDriveRemoved, &eventMessage{Removed: &driveRemovedData{SharingID: s.SID, Instance: inst.Domain, At: at, Reason: reason}})
}

// removedRootID names the document of the stack that keeps the sharings of a
// removed drive by its root, until the root is destroyed. It lies among the
// private documents of the pointers, which no permission reaches.
func removedRootID(fileID string) string { return "removed-root:" + fileID }

// keepRemovedRoot records the drive on its kept root, in that state. A root
// in the trash stays trashed. It returns the other drives of the root when it
// moves them to the trash, for them to be told trashed too.
func keepRemovedRoot(inst *instance.Instance, fileID, sid, state string) ([]string, error) {
	id := removedRootID(fileID)
	mu := config.Lock().ReadWrite(inst, id)
	if err := mu.Lock(); err != nil {
		return nil, err
	}
	defer mu.Unlock()
	doc := couchdb.JSONDoc{Type: consts.PointerSyncs, M: map[string]interface{}{}}
	err := couchdb.GetDoc(inst, consts.PointerSyncs, id, &doc)
	if err != nil && !couchdb.IsNotFoundError(err) {
		return nil, err
	}
	sids, _ := doc.M["sids"].([]interface{})
	known := slices.Contains(sids, interface{}(sid))
	exists, was := doc.Rev() != "", keptRootState(&doc)
	if exists && was == rootTrashed {
		state = rootTrashed
	}
	if known && was == state {
		return nil, nil
	}
	var others []string
	if exists && state == rootTrashed && was != rootTrashed {
		for _, v := range sids {
			if other, _ := v.(string); other != sid {
				others = append(others, other)
			}
		}
	}
	doc.Type = consts.PointerSyncs
	if !known {
		doc.M["sids"] = append(sids, sid)
	}
	doc.M["state"] = state
	if exists {
		err = couchdb.UpdateDoc(inst, &doc)
	} else {
		doc.M["_id"] = id
		err = couchdb.CreateNamedDocWithDB(inst, &doc)
	}
	if err != nil {
		return nil, err
	}
	return others, nil
}

// drivesDestroyed tells the permanent deletion of the removed drives whose
// root is among the destroyed files and directories. The drive may be long
// gone by then: its root was kept when it was removed. One read for all the
// IDs, and no lock: the deletion of the kept root decides who tells it.
func drivesDestroyed(db prefixer.Prefixer, ids []string) {
	if !followsEveryDrive() || len(ids) == 0 {
		return
	}
	at := time.Now().UTC()
	log := logger.WithDomain(db.DomainName()).WithNamespace("pointer")
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = removedRootID(id)
	}
	var kept []*couchdb.JSONDoc
	err := couchdb.GetAllDocs(db, consts.PointerSyncs, &couchdb.AllDocsRequest{Keys: keys}, &kept)
	if err != nil {
		if !couchdb.IsNoDatabaseError(err) {
			log.Errorf("Cannot read the roots of the removed drives: %s", err)
		}
		return
	}
	var inst *instance.Instance
	for _, doc := range kept {
		if doc == nil {
			continue
		}
		doc.Type = consts.PointerSyncs
		if err := couchdb.DeleteDoc(db, doc); err != nil {
			if !couchdb.IsNotFoundError(err) && !couchdb.IsConflictError(err) {
				log.Errorf("Cannot drop the root %s of a removed drive: %s", doc.ID(), err)
			}
			continue
		}
		if inst == nil {
			if inst, err = lifecycle.GetInstance(db.DomainName()); err != nil {
				log.Errorf("Cannot tell the destruction of the drives: %s", err)
				return
			}
		}
		root := doc.ID()[len(removedRootID("")):]
		sids, _ := doc.M["sids"].([]interface{})
		for _, v := range sids {
			sid, _ := v.(string)
			if !removedDriveOf(inst, sid, root) {
				log.Warnf("Drive %s is not a removed drive of root %s, its destruction is not told", sid, root)
				continue
			}
			pushDriveEvent(inst, sid, rabbitmq.RoutingKeyDriveDestroyed, &eventMessage{Removed: &driveRemovedData{SharingID: sid, Instance: inst.Domain, At: at}})
		}
	}
}

// The kept root of a removed drive is revoked while it stays in place after
// the revocation, trashed while it lies in the trash, restored once it is back
// from the trash. Each change of state is told once, by whoever writes it.
const (
	rootRevoked  = "revoked"
	rootTrashed  = "trashed"
	rootRestored = "restored"
)

// keptRootState reads the state of a kept root: one kept before the states
// were written, or as removed, is a trashed one.
func keptRootState(doc *couchdb.JSONDoc) string {
	switch state, _ := doc.M["state"].(string); state {
	case rootRevoked, rootRestored:
		return state
	}
	return rootTrashed
}

// driveRestored tells the restoration of the removed drives whose root, a
// folder or a file, comes back from the trash. The drive stays revoked, the
// root is a plain one: the service takes its workspace out of the trash.
func driveRestored(db prefixer.Prefixer, id string) {
	moveKeptRoot(db, id, []string{rootTrashed}, rootRestored, rabbitmq.RoutingKeyDriveRestored, "")
}

// driveTrashed tells the removal by the trash when the root of a removed
// drive, left in place or restored, goes to the trash. The trash of the root
// of an active drive is told by its revocation.
func driveTrashed(db prefixer.Prefixer, id string) {
	moveKeptRoot(db, id, []string{rootRevoked, rootRestored}, rootTrashed, rabbitmq.RoutingKeyDriveRemoved, reasonTrashed)
}

// moveKeptRoot moves a kept root from one of the states to the other and
// tells it for each of its drives. The kept root stays, as a later
// destruction still needs it.
func moveKeptRoot(db prefixer.Prefixer, id string, from []string, to, typ, reason string) {
	if !followsEveryDrive() {
		return
	}
	at := time.Now().UTC()
	log := logger.WithDomain(db.DomainName()).WithNamespace("pointer")
	doc := couchdb.JSONDoc{}
	if err := couchdb.GetDoc(db, consts.PointerSyncs, removedRootID(id), &doc); err != nil {
		if !couchdb.IsNotFoundError(err) && !couchdb.IsNoDatabaseError(err) {
			log.Errorf("Cannot read the root %s of a removed drive: %s", id, err)
		}
		return
	}
	if !slices.Contains(from, keptRootState(&doc)) {
		return
	}
	doc.Type = consts.PointerSyncs
	doc.M["state"] = to
	if err := couchdb.UpdateDoc(db, &doc); err != nil {
		if !couchdb.IsConflictError(err) {
			log.Errorf("Cannot write the state of the root %s of a removed drive: %s", id, err)
		}
		return
	}
	inst, err := lifecycle.GetInstance(db.DomainName())
	if err != nil {
		log.Errorf("Cannot tell the %s drives of root %s: %s", to, id, err)
		return
	}
	sids, _ := doc.M["sids"].([]interface{})
	for _, v := range sids {
		sid, _ := v.(string)
		if !removedDriveOf(inst, sid, id) {
			log.Warnf("Drive %s is not a removed drive of root %s, it is not told %s", sid, id, to)
			continue
		}
		pushDriveEvent(inst, sid, typ, &eventMessage{Removed: &driveRemovedData{SharingID: sid, Instance: inst.Domain, At: at, Reason: reason}})
	}
}

// removedDriveOf tells if the sharing is a drive of the instance on that root
// that is no longer active, or a drive already deleted, as a revoked drive is.
func removedDriveOf(inst *instance.Instance, sid, root string) bool {
	if sid == "" {
		return false
	}
	s, err := sharing.FindSharing(inst, sid)
	if couchdb.IsNotFoundError(err) {
		return true
	}
	if err != nil || !s.Owner || !s.Drive || s.Active {
		return false
	}
	rule := s.FirstFilesRule()
	return rule != nil && slices.Contains(rule.Values, root)
}

// pushDriveEvent pushes the job that publishes the creation, the removal or
// the destruction of a shared drive, for the side services that keep a space
// per drive.
func pushDriveEvent(inst *instance.Instance, sid, typ string, msg *eventMessage) {
	log := inst.Logger().WithNamespace("pointer")
	id, err := uuid.NewV7()
	if err != nil {
		log.Errorf("Cannot push the %s event of drive %s: %s", typ, sid, err)
		return
	}
	msg.ID, msg.Type = id.String(), typ
	raw, err := job.NewMessage(msg)
	if err == nil {
		_, err = job.System().PushJob(inst, &job.JobRequest{WorkerType: WorkerEvents, Message: raw})
	}
	if err != nil {
		log.Errorf("Cannot push the %s event of drive %s: %s", typ, sid, err)
	}
}
