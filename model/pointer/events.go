package pointer

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"time"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/messaging"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/gofrs/uuid/v5"
)

// WorkerEvents publishes the events of the pointer files on the activity
// exchange, for the side services of Docs and Grist.
const WorkerEvents = "pointer-events"

// eventTypes are the CloudEvent types of the actions on a pointer file.
var eventTypes = map[capture.Action]string{
	capture.Renamed:  rabbitmq.RoutingKeyDriveFileUpdated,
	capture.Trashed:  rabbitmq.RoutingKeyDriveFileTrashed,
	capture.Restored: rabbitmq.RoutingKeyDriveFileRestored,
	capture.Moved:    rabbitmq.RoutingKeyDriveFileMoved,
}

// Who acts, in the by field of an event.
const (
	byOwner  = "owner"
	byMember = "member"
	byLink   = "link"
	byOther  = "other"
)

func init() {
	capture.Register(wantsEvent, consumeEvent)
	job.AddWorker(&job.WorkerConfig{
		WorkerType:   WorkerEvents,
		Concurrency:  runtime.NumCPU(),
		MaxExecCount: 5,
		Reserved:     true,
		Timeout:      time.Minute,
		// 10, 20, 40 and 80 s, enough for a broker restart.
		RetryDelay: 10 * time.Second,
		ErrorHook:  retryEvent,
		WorkerFunc: workEvent,
	})
}

// retryEvent tells if a failed publish is worth another try. It is not when
// no side service has bound its queue yet, when the context of the instance
// has no RabbitMQ, or when the stack shuts down. A timeout is.
func retryEvent(err error) bool {
	return !errors.Is(err, rabbitmq.ErrPublishReturned) &&
		!errors.Is(err, rabbitmq.ErrManagerNotFound) &&
		!errors.Is(err, context.Canceled)
}

// RenamedInItsFolder tells if a write renamed a pointer within its folder,
// out of the trash, with pointers.rename_events on: the app of its document
// takes the new name as its title. A move, even with a new name, is not a
// rename. It reads no database, before the routes check the scope.
func RenamedInItsFolder(old, file *vfs.FileDoc) bool {
	return config.GetConfig().PointerRenameEvents && !file.Trashed && file.DocName != old.DocName &&
		file.DirID == old.DirID && file.Mime == old.Mime && isRenamePointer(file.Pointer)
}

// isRenamePointer tells if a file holds the identity of a document: a copy
// still waiting for its own document is not renamed in the app.
func isRenamePointer(identity *vfs.Pointer) bool {
	return identity != nil && identity.ExternalID != "" && identity.CopyOf == ""
}

// eventType is the CloudEvent type of an action: the creation of a copy of a
// pointer, waiting for its own document, is told as a copy.
func eventType(e capture.Event) string {
	if e.Action == capture.Created {
		if isPendingCopy(e.Item.Pointer) {
			return rabbitmq.RoutingKeyDriveFileCopied
		}
		return ""
	}
	return eventTypes[e.Action]
}

func wantsEvent(e capture.Event) bool {
	if isFolderTrash(e) {
		return len(config.GetConfig().PointerSenders) > 0
	}
	if eventType(e) == "" || e.Item.Type != consts.FileType || e.Item.Pointer == nil {
		return false
	}
	switch e.Action {
	case capture.Created:
		// Only an app that sends pointer commands can take a copy in.
		return config.GetConfig().PointerCommands
	case capture.Renamed:
		return config.GetConfig().PointerRenameEvents && isRenamePointer(e.Item.Pointer)
	case capture.Moved:
		// Only an app that sends pointer commands can answer a move.
		return config.GetConfig().PointerCommands && e.Before != nil && isRenamePointer(e.Item.Pointer)
	}
	return true
}

// TellDestroyed pushes the event of a pointer a person destroyed, by any
// route. The event is made in the request, from the file read before it went:
// the job would find nothing to read. Only a side service of pointers reads
// it, as the trash of a folder.
func TellDestroyed(inst *instance.Instance, file *vfs.FileDoc, origin capture.Origin) {
	if len(config.GetConfig().PointerSenders) == 0 || !isRenamePointer(file.Pointer) {
		return
	}
	now := time.Now()
	item := capture.FileItem(file)
	item.UpdatedAt = now
	msg, err := newEventMessage(capture.Event{Action: capture.Trashed, Item: item, Origin: origin, Time: now})
	if err == nil {
		msg.Type = rabbitmq.RoutingKeyDriveFileDestroyed
		err = pushEventJob(inst, msg)
	}
	if err != nil {
		inst.Logger().WithNamespace("pointer").Errorf("Cannot push the destroyed event of %s: %s", file.ID(), err)
	}
}

// isFolderTrash tells if a folder went to the trash or came out of it: each
// pointer under it is told, by the job of the folder.
func isFolderTrash(e capture.Event) bool {
	return e.Item.Type == consts.DirType && (e.Action == capture.Trashed || e.Action == capture.Restored)
}

// consumeEvent pushes a job per event, so that an outage of the broker loses
// no event.
func consumeEvent(inst *instance.Instance, e capture.Event) {
	if isFolderTrash(e) {
		gesture, err := uuid.NewV7()
		if err == nil {
			err = pushFolderMove(inst, &folderMove{DirID: e.Item.ID, Action: e.Action, Origin: e.Origin, At: e.Time.UTC(), Gesture: gesture.String()})
		}
		if err != nil {
			inst.Logger().WithNamespace("pointer").Errorf("Cannot push the %s job of the folder %s: %s", e.Action, e.Item.ID, err)
		}
		return
	}
	msg, err := newEventMessage(e)
	var raw job.Message
	if err == nil {
		raw, err = job.NewMessage(msg)
	}
	if err == nil {
		_, err = job.System().PushJob(inst, &job.JobRequest{WorkerType: WorkerEvents, Message: raw})
	}
	if err != nil {
		inst.Logger().WithNamespace("pointer").
			Errorf("Cannot push the %s event of %s: %s", e.Action, e.Item.ID, err)
	}
}

func workEvent(ctx *job.TaskContext) error {
	var msg eventMessage
	if err := ctx.UnmarshalMessage(&msg); err != nil {
		return err
	}
	// Told only when the move changes the drive of the pointer.
	if msg.Type == rabbitmq.RoutingKeyDriveFileMoved && msg.Data.From != nil && !msg.Decided {
		if told, err := decideMove(ctx.Instance, &msg); err != nil || !told {
			return err
		}
	}
	if msg.Type == rabbitmq.RoutingKeyDriveFileCopied {
		if told, err := tellCopyDrive(ctx.Instance, &msg); err != nil || !told {
			return err
		}
	}
	if stale, err := staleDriveCreation(ctx.Instance, &msg); err != nil || stale {
		return err
	}
	sent, err := publishEvent(ctx, ctx.Publisher, ctx.Instance, &msg)
	// A stop of the stack cancels the job: no try in memory, but the event
	// is kept for later.
	stopping := errors.Is(err, context.Canceled)
	switch {
	case err != nil && (retryEvent(err) || stopping):
		// The retries of the job run in memory, for minutes: a stop of the
		// stack, or a longer outage of the broker, would lose the event. From
		// the first failure, a trigger stored in CouchDB pushes it again; each
		// try stores it, in case an earlier one could not.
		if errr := retryLater(ctx.Instance, msg, time.Now()); errr != nil {
			ctx.Logger().Errorf("Cannot retry the event %s later: %s", msg.ID, errr)
		}
	case ctx.ExecCount() > 0 && (err == nil || (!retryEvent(err) && !stopping)):
		// Sent, or no retry helps: the trigger of the first failure goes.
		if errd := dropLaterRetry(ctx.Instance, msg); errd != nil {
			ctx.Logger().Errorf("Cannot drop the later retry of the event %s: %s", msg.ID, errd)
		}
	}
	// Without RabbitMQ, nothing was sent: the creation stays pending.
	if sent && msg.Type == rabbitmq.RoutingKeyDriveFileCreated {
		return sentPending(ctx.Instance, msg.Data.ID)
	}
	// A member change that took a right away has a trace, named by its ID.
	if sent && msg.Member != nil {
		return dropMemberLoss(ctx.Instance, lossTraceID(msg.ID))
	}
	return err
}

// The delays of the retries after the ones of the job, replaced by the tests.
var (
	firstLaterRetry = 5 * time.Minute
	lastLaterRetry  = 15 * time.Minute
	retriesFor      = 24 * time.Hour
)

// retryLater pushes the job of the event again with an @in trigger, which
// survives a restart of the stack: after 5 minutes, then twice longer each
// time up to 15 minutes. A retry is stored for 24 hours from the first
// failure, and the last one fires up to 15 minutes later. The event keeps its
// ID.
func retryLater(inst *instance.Instance, msg eventMessage, now time.Time) error {
	if msg.FailingSince.IsZero() {
		msg.FailingSince = now.UTC()
	}
	if now.Sub(msg.FailingSince) > retriesFor {
		inst.Logger().WithNamespace("pointer").
			Errorf("Event %s given up after %s of failures", msg.ID, retriesFor)
		return nil
	}
	delay := laterRetryDelay(msg.Retries)
	msg.Retries++
	raw, err := job.NewMessage(&msg)
	if err != nil {
		return err
	}
	// One try per fired retry: it stores the next one itself, and holds no
	// worker for the minutes of the retries in memory.
	t, err := job.NewTrigger(inst, job.TriggerInfos{TID: laterRetryID(msg.ID, msg.Retries), Type: "@in",
		WorkerType: WorkerEvents, Arguments: delay.String(), Options: &job.JobOptions{MaxExecCount: 1}}, raw)
	if err != nil {
		return err
	}
	if err := job.System().AddTrigger(t); err != nil && !couchdb.IsConflictError(err) {
		return err
	}
	// A conflict: an earlier try already stored this retry.
	return nil
}

// laterRetryID names the trigger of a retry, so that it can be deleted
// without reading the other triggers of the instance.
func laterRetryID(eventID string, retries int) string {
	return fmt.Sprintf("%s-%s-%d", WorkerEvents, eventID, retries)
}

// laterRetryDelay is the delay before the later retry that follows the ones
// already done.
func laterRetryDelay(retries int) time.Duration {
	return min(firstLaterRetry<<min(retries, 8), lastLaterRetry)
}

// dropLaterRetry deletes the trigger that would push the event again: the
// one stored at the failure of this try.
func dropLaterRetry(inst *instance.Instance, msg eventMessage) error {
	err := job.System().DeleteTrigger(inst, laterRetryID(msg.ID, msg.Retries+1))
	if errors.Is(err, job.ErrNotFoundTrigger) {
		return nil
	}
	return err
}

// staleDriveCreation tells if a creation retried late is for a drive that is
// gone or inactive by now: its removal has been told, and the creation would
// come after it.
func staleDriveCreation(inst *instance.Instance, msg *eventMessage) (bool, error) {
	if msg.Created == nil {
		return false, nil
	}
	s, err := sharing.FindSharing(inst, msg.Created.SharingID)
	if couchdb.IsNotFoundError(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return !s.Active, nil
}

// publishEvent publishes the event, and tells if it was sent: without
// RabbitMQ for the context, no side service reads the events, and it is not.
func publishEvent(ctx context.Context, pub messaging.Publisher, inst *instance.Instance, msg *eventMessage) (bool, error) {
	var req rabbitmq.PublishRequest
	switch {
	case msg.Member != nil:
		req = memberRequest(inst, msg)
	case msg.Created != nil:
		req = driveRequest(inst, msg.ID, msg.Type, msg.Created.At, msg.Created)
	case msg.Removed != nil:
		req = driveRequest(inst, msg.ID, msg.Type, msg.Removed.At, msg.Removed)
	case msg.Renamed != nil:
		req = driveRequest(inst, msg.ID, msg.Type, msg.Renamed.At, msg.Renamed)
	default:
		var email string
		if ownerSub(inst, msg.Data.By) != "" {
			// The e-mail only helps the side service find the owner.
			email, _ = inst.SettingsEMail()
		}
		req = eventRequest(inst, email, msg)
	}
	err := pub.Publish(ctx, req)
	if errors.Is(err, rabbitmq.ErrNotConfigured) {
		return false, nil
	}
	return err == nil, err
}

// eventMessage is the message of a pointer-events job: the CloudEvent, made
// when the action is done, so that a retry sends the same ID.
type eventMessage struct {
	ID   string   `json:"id"`
	Type string   `json:"type"`
	Data fileData `json:"data"`
	// Time and Member are set for the event of a member of a shared drive,
	// instead of Data.
	Time   time.Time   `json:"time,omitzero"`
	Member *memberData `json:"member,omitempty"`
	// Decided is set when the drives of a move are already told: the folder
	// of the pointer moved with it, so it cannot tell the drive it left.
	Decided bool `json:"decided,omitempty"`
	// FailingSince and Retries count the retries pushed after the ones of
	// the job.
	FailingSince time.Time `json:"failing_since,omitzero"`
	Retries      int       `json:"retries,omitempty"`
	// Created is the state of a drive that was just created, instead of Data.
	Created *driveState `json:"created,omitempty"`
	// Removed is a drive that was just removed, instead of Data.
	Removed *driveRemovedData `json:"removed,omitempty"`
	// Renamed is a drive whose name was just changed, instead of Data.
	Renamed *driveRenamedData `json:"renamed,omitempty"`
}

// fileData is the data of a com.twake.drive.file event, as the side services
// of Docs and Grist read it.
type fileData struct {
	ID       string            `json:"id"`
	Instance string            `json:"instance"`
	DirID    string            `json:"dir_id,omitempty"`
	Name     string            `json:"name"`
	Mime     string            `json:"mime"`
	Metadata map[string]string `json:"metadata"`
	// By is who acts: owner, member, link or other. It is absent when the
	// stack writes for the side service.
	By string `json:"by,omitempty"`
	// WrittenBy is the app of the side service the stack wrote for.
	WrittenBy string `json:"written_by,omitempty"`
	// CreationProof is the proof of the command that asked for the creation.
	CreationProof string `json:"creation_proof,omitempty"`
	DriveID       string `json:"drive_id,omitempty"`
	DriveName     string `json:"drive_name,omitempty"`
	// Owner is the owner of the instance, for the actions of the owner and of
	// the members of their drives. It is absent for link and other, and on an
	// organization instance.
	Owner *eventOwner `json:"actor,omitempty"`
	// Author is the member of a shared drive who acts.
	Author *eventAuthor `json:"author,omitempty"`
	// From is the file before a rename: the service takes its name as the
	// title when the new name is only the suffix.
	From      *eventFrom `json:"from,omitempty"`
	UpdatedAt time.Time  `json:"updated_at"`
}

type eventFrom struct {
	ID       string `json:"id"`
	Instance string `json:"instance"`
	DirID    string `json:"dir_id,omitempty"`
	DriveID  string `json:"drive_id,omitempty"`
	Name     string `json:"name,omitempty"`
}

type eventOwner struct {
	Sub   string `json:"sub"`
	Email string `json:"email,omitempty"`
}

type eventAuthor struct {
	Instance string `json:"instance"`
	Email    string `json:"email,omitempty"`
}

func newEventMessage(e capture.Event) (*eventMessage, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	// The time of the write orders the events of a file: the capture comes
	// after the other work of the request.
	at := e.Item.UpdatedAt
	if at.IsZero() {
		at = e.Time
	}
	data := fileData{
		ID:        e.Item.ID,
		DirID:     e.Item.DirID,
		Name:      e.Item.Name,
		Mime:      e.Item.Mime,
		Metadata:  pointerMetadata(e.Item),
		By:        actedBy(e.Origin),
		UpdatedAt: at.UTC(),
	}
	if data.By == byMember {
		data.Author = &eventAuthor{Instance: e.Actor.Domain, Email: e.Actor.Email}
	}
	if e.Before != nil {
		data.From = &eventFrom{ID: e.Before.ID, Name: e.Before.Name}
	}
	if e.Action == capture.Moved && e.Before != nil {
		data.From.DirID = e.Before.DirID
		data.From.Instance = e.Before.Instance
		// The move route keeps the cozyMetadata of the file as it was.
		data.UpdatedAt = e.Time.UTC()
	}
	return &eventMessage{ID: id.String(), Type: eventType(e), Data: data}, nil
}

func actedBy(origin capture.Origin) string {
	switch actor := origin.Actor; {
	case actor.Service:
		return byOther
	case actor.Owner:
		return byOwner
	case origin.Via.Type == capture.ViaLink:
		return byLink
	case origin.Via.Type == capture.ViaSharing && !actor.Anonymous:
		return byMember
	default:
		return byOther
	}
}

// ownerSub is the OIDC subject of the owner, when the event names them.
func ownerSub(inst *instance.Instance, by string) string {
	if (by == byOwner || by == byMember) && !inst.IsOrganizationInstance() {
		return inst.OIDCID
	}
	return ""
}

func eventRequest(inst *instance.Instance, ownerEmail string, msg *eventMessage) rabbitmq.PublishRequest {
	data := msg.Data
	data.Instance = inst.Domain
	if data.From != nil {
		from := *data.From
		if from.Instance == "" {
			from.Instance = inst.Domain
		}
		data.From = &from
	}
	if sub := ownerSub(inst, data.By); sub != "" {
		data.Owner = &eventOwner{Sub: sub, Email: ownerEmail}
	}
	return rabbitmq.ActivityRequest(inst.ContextName, rabbitmq.CloudEvent{
		ID:       msg.ID,
		Type:     msg.Type,
		Time:     data.UpdatedAt,
		TwakeOrg: inst.OrgID,
		Data:     data,
	})
}

func pointerMetadata(item capture.Item) map[string]string {
	metadata := map[string]string{"externalId": item.Pointer.ExternalID}
	if item.Pointer.Role != "" {
		metadata["externalRole"] = item.Pointer.Role
	}
	if item.Pointer.CopyOf != "" {
		metadata["externalCopyOf"] = item.Pointer.CopyOf
	}
	return metadata
}
