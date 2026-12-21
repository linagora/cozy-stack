package pointer

import (
	"errors"
	"runtime"
	"time"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
)

// WorkerEvents publishes the events of the pointer files on the activity
// exchange, for the side services of Docs and Grist.
const WorkerEvents = "pointer-events"

// eventTypes are the CloudEvent types of the actions on a pointer file.
var eventTypes = map[capture.Action]string{
	capture.Trashed:  "com.twake.drive.file.trashed.v1",
	capture.Restored: "com.twake.drive.file.restored.v1",
}

func init() {
	capture.Register(wantsEvent, consumeEvent)
	job.AddWorker(&job.WorkerConfig{
		WorkerType:   WorkerEvents,
		Concurrency:  runtime.NumCPU(),
		MaxExecCount: 5,
		Reserved:     true,
		Timeout:      time.Minute,
		WorkerFunc:   workEvent,
	})
}

func wantsEvent(e capture.Event) bool {
	_, ok := eventTypes[e.Action]
	return ok && e.Item.Type == consts.FileType && e.Item.Pointer != nil
}

// consumeEvent pushes a job per event, so that a restart of the stack or an
// outage of the broker loses no event.
func consumeEvent(inst *instance.Instance, e capture.Event) {
	msg, err := job.NewMessage(e)
	if err == nil {
		_, err = job.System().PushJob(inst, &job.JobRequest{WorkerType: WorkerEvents, Message: msg})
	}
	if err != nil {
		inst.Logger().WithNamespace("pointer").
			Errorf("Cannot push the %s event of %s: %s", e.Action, e.Item.ID, err)
	}
}

func workEvent(ctx *job.TaskContext) error {
	var e capture.Event
	if err := ctx.UnmarshalMessage(&e); err != nil {
		return err
	}
	// The e-mail only helps Docs find the owner: the event goes without it.
	email, _ := ctx.Instance.SettingsEMail()
	// The ID of the job stays the same on a retry, so the event keeps its ID.
	err := ctx.Publisher.Publish(ctx, eventRequest(ctx.Instance, ctx.ID(), email, e))
	// Without RabbitMQ, no side service reads the events.
	if errors.Is(err, rabbitmq.ErrNotConfigured) {
		return nil
	}
	return err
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
	// By is who acts: owner, member, link or other.
	By string `json:"by"`
	// Actor is the owner of the instance, absent on an organization instance.
	Actor *eventActor `json:"actor,omitempty"`
	// Author is the member of a shared drive who acts.
	Author    *eventAuthor `json:"author,omitempty"`
	UpdatedAt time.Time    `json:"updated_at"`
}

type eventActor struct {
	Sub   string `json:"sub"`
	Email string `json:"email,omitempty"`
}

type eventAuthor struct {
	Instance string `json:"instance"`
	Email    string `json:"email,omitempty"`
}

func eventRequest(inst *instance.Instance, id, ownerEmail string, e capture.Event) rabbitmq.PublishRequest {
	at := e.Time.UTC()
	data := fileData{
		ID:        e.Item.ID,
		Instance:  inst.Domain,
		DirID:     e.Item.DirID,
		Name:      e.Item.Name,
		Mime:      e.Item.Mime,
		Metadata:  pointerMetadata(e.Item),
		By:        "other",
		UpdatedAt: at,
	}
	switch actor := e.Actor; {
	case actor.Owner:
		data.By = "owner"
	case e.Via.Type == capture.ViaLink:
		data.By = "link"
	case e.Via.Type == capture.ViaSharing && !actor.Anonymous:
		data.By = "member"
		data.Author = &eventAuthor{Instance: actor.Domain, Email: actor.Email}
	}
	if (data.By == "owner" || data.By == "member") && inst.OIDCID != "" {
		data.Actor = &eventActor{Sub: inst.OIDCID, Email: ownerEmail}
	}
	return rabbitmq.ActivityRequest(inst.ContextName, rabbitmq.CloudEvent{
		ID:       id,
		Type:     eventTypes[e.Action],
		Time:     at,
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
