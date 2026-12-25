package pointer

import (
	"context"
	"errors"
	"runtime"
	"time"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/messaging"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/gofrs/uuid/v5"
)

// WorkerEvents publishes the events of the pointer files on the activity
// exchange, for the side services of Docs and Grist.
const WorkerEvents = "pointer-events"

const renameEventsFlag = "drive.pointer_rename_events.enabled"

// eventTypes are the CloudEvent types of the actions on a pointer file.
var eventTypes = map[capture.Action]string{
	capture.Renamed:  rabbitmq.RoutingKeyDriveFileUpdated,
	capture.Trashed:  rabbitmq.RoutingKeyDriveFileTrashed,
	capture.Restored: rabbitmq.RoutingKeyDriveFileRestored,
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

// ShouldCaptureRename checks the explicit instance opt-in without I/O, before
// the request validates the pointer's scope.
func ShouldCaptureRename(inst *instance.Instance, file *vfs.FileDoc) bool {
	enabled, _ := inst.FeatureFlags[renameEventsFlag].(bool)
	return enabled && isDocsRenamePointer(file.Mime, file.Pointer)
}

func isDocsRenamePointer(mime string, identity *vfs.Pointer) bool {
	return mime == "application/vnd.twake.docs" && identity != nil &&
		identity.ExternalID != "" && identity.CopyOf == ""
}

func wantsEvent(e capture.Event) bool {
	_, ok := eventTypes[e.Action]
	if !ok || e.Item.Type != consts.FileType || e.Item.Pointer == nil {
		return false
	}
	if e.Action == capture.Renamed {
		return isDocsRenamePointer(e.Item.Mime, e.Item.Pointer)
	}
	return true
}

// consumeEvent pushes a job per event, so that an outage of the broker loses
// no event.
func consumeEvent(inst *instance.Instance, e capture.Event) {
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
	if stale, err := staleDriveCreation(ctx.Instance, &msg); err != nil || stale {
		return err
	}
	sent, err := publishEvent(ctx, ctx.Publisher, ctx.Instance, &msg)
	if err != nil {
		return err
	}
	// Without RabbitMQ, nothing was sent: the creation stays pending.
	if sent && msg.Type == rabbitmq.RoutingKeyDriveFileCreated {
		return sentPending(ctx.Instance, msg.Data.ID)
	}
	return nil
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
	Author    *eventAuthor `json:"author,omitempty"`
	UpdatedAt time.Time    `json:"updated_at"`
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
	return &eventMessage{ID: id.String(), Type: eventTypes[e.Action], Data: data}, nil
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
