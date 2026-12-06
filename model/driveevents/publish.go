package driveevents

import (
	"time"

	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/gofrs/uuid/v5"
)

func work(ctx *job.TaskContext) error {
	if !config.PointerPreview() {
		return nil
	}
	var event rabbitmq.CloudEvent
	if err := ctx.UnmarshalMessage(&event); err != nil {
		return err
	}
	event.TwakeOrg = ctx.Instance.OrgID
	if ctx.Publisher == nil {
		return nil
	}
	return ctx.Publisher.Publish(ctx, rabbitmq.ActivityRequest(ctx.Instance.ContextName, event))
}

// Emit pushes the job publishing an event, and logs a failure: the write it
// tells is done.
func Emit(db prefixer.Prefixer, eventType string, data any) {
	_ = Publish(db, eventType, data)
}

// Publish pushes the job publishing an event, and returns the failure, for a
// caller that can be redelivered. The event id is chosen here, once.
func Publish(db prefixer.Prefixer, eventType string, data any) error {
	if !config.PointerPreview() {
		return nil
	}
	log := logger.WithDomain(db.DomainName()).WithNamespace("drive-events")
	id, err := uuid.NewV7()
	if err != nil {
		log.Errorf("Cannot emit %s: %s", eventType, err)
		return err
	}
	msg, err := job.NewMessage(rabbitmq.CloudEvent{
		ID:   id.String(),
		Type: eventType,
		Time: time.Now().UTC(),
		Data: data,
	})
	sys := job.SystemUnsafe()
	if sys == nil || !config.GetConfig().RabbitMQ.Enabled {
		return nil // nowhere to publish
	}
	if err == nil {
		_, err = sys.PushJob(db, &job.JobRequest{WorkerType: WorkerType, Message: msg})
	}
	if err != nil {
		// shortcut: the event is lost if the job cannot be pushed right after
		// the write; an outbox written in the same CouchDB update would not lose it
		log.Errorf("Cannot emit %s: %s", eventType, err)
		return err
	}
	log.Infof("Emitted %s %s", eventType, id)
	return nil
}

var emit = Emit
