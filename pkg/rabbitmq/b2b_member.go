package rabbitmq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/utils"
	amqp "github.com/rabbitmq/amqp091-go"
)

// B2BMemberUpdatedMessage is a b2b.member.updated message of the directory.
// Only a change of the email is read: previousEmail is set for it alone.
type B2BMemberUpdatedMessage struct {
	UUID          string `json:"uuid"`
	Email         string `json:"email"`
	PreviousEmail string `json:"previousEmail"`
	WorkspaceURL  string `json:"workspaceUrl"`
	Timestamp     string `json:"timestamp"`
}

// maxClockSkew is how far ahead of the clock of the stack a date of the
// directory may be.
const maxClockSkew = 5 * time.Minute

// B2BMemberUpdatedHandler changes the email of the instance of a member.
type B2BMemberUpdatedHandler struct{}

// NewB2BMemberUpdatedHandler creates the handler of b2b.member.updated.
func NewB2BMemberUpdatedHandler() *B2BMemberUpdatedHandler {
	return &B2BMemberUpdatedHandler{}
}

// Handle applies the change of the email of a member, unless the instance
// has a newer one. The emails stay out of the logs. A change that fails for
// a reason that may pass, such as an email another instance still holds,
// waits before it goes back to the queue.
func (h *B2BMemberUpdatedHandler) Handle(ctx context.Context, d amqp.Delivery) error {
	err := h.handle(d)
	if err != nil && !errors.Is(err, ErrMalformed) {
		BackOff(ctx, d)
	}
	return err
}

func (h *B2BMemberUpdatedHandler) handle(d amqp.Delivery) error {
	var msg B2BMemberUpdatedMessage
	if err := json.Unmarshal(d.Body, &msg); err != nil {
		return fmt.Errorf("b2b.member.updated: %w: %w", ErrMalformed, err)
	}
	// Compared normalized, saved with its case, as the admin route does.
	given := strings.TrimSpace(msg.Email)
	email := utils.NormalizeEmail(given)
	previous := utils.NormalizeEmail(msg.PreviousEmail)
	if previous == "" || email == "" || previous == email {
		return nil
	}
	host := strings.TrimSpace(msg.WorkspaceURL)
	if u, err := url.Parse(host); err == nil && u.Host != "" {
		host = u.Host
	}
	// The directory names no workspace for a member who has no instance yet:
	// there is no email to change.
	if host == "" {
		log.Infof("b2b.member.updated: change of email acked: no workspaceUrl")
		return nil
	}
	at, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(msg.Timestamp))
	if err != nil {
		return fmt.Errorf("b2b.member.updated: %w: timestamp: %w", ErrMalformed, err)
	}
	// Saved, a date far ahead would drop every later change of the directory.
	if at.After(time.Now().Add(maxClockSkew)) {
		return fmt.Errorf("b2b.member.updated: %w: timestamp %s is ahead", ErrMalformed, at)
	}
	// Unknown here, it may be on another stack that reads the queue.
	inst, err := lifecycle.GetInstance(host)
	if err != nil {
		return fmt.Errorf("b2b.member.updated: get instance %s: %w", host, err)
	}
	return withDirectoryEmailLock(inst, func(inst *instance.Instance) error {
		log := inst.Logger().WithNamespace("b2b.member.updated")
		if inst.IsOrganizationInstance() {
			log.Infof("Change dropped: organization instance")
			return nil
		}
		if done := inst.EmailChangedAt; done != nil && !at.After(*done) {
			// The same change again, after its hook failed once the email was
			// saved: the hook runs again. It only pushes a job, under the lock.
			if at.Equal(*done) && inst.Email == email && instance.OnEmailChanged != nil {
				return instance.OnEmailChanged(inst)
			}
			log.Infof("Change of %s dropped: the instance has a change of %s", at, *done)
			return nil
		}
		if err := lifecycle.Patch(inst, &lifecycle.Options{Email: given, EmailChangedAt: &at}); err != nil {
			return fmt.Errorf("b2b.member.updated: %s: %w", inst.Domain, err)
		}
		log.Infof("Email changed as of %s", at)
		return nil
	})
}

// The two queues run independently. Read both documents after taking the
// instance lock so a stale delivery cannot overwrite newer settings.
func withDirectoryEmailLock(inst *instance.Instance, apply func(*instance.Instance) error) error {
	mu := config.Lock().LongOperation(inst, "directory-email")
	if err := mu.Lock(); err != nil {
		return err
	}
	defer mu.Unlock()

	fresh, err := lifecycle.GetInstance(inst.Domain)
	if err != nil {
		return err
	}
	return apply(fresh)
}
