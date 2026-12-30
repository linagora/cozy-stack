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

// emailHolders finds the instances that hold an email. The tests replace it
// to take the email in the meantime.
var emailHolders = instance.FindByEmail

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
	log := inst.Logger().WithNamespace("b2b.member.updated")
	// It keeps no email: its settings would be changed, and the instance
	// email never.
	if inst.IsOrganizationInstance() {
		log.Infof("Change dropped: organization instance")
		return nil
	}

	if done := inst.EmailChangedAt; done != nil && !at.After(*done) {
		log.Infof("Change of %s dropped: the instance has a change of %s", at, *done)
		return nil
	}

	// Another instance may hold the email while its own change waits: the
	// message comes back until then, and nothing is written.
	holders, err := emailHolders(email)
	if err != nil {
		return err
	}
	for _, holder := range holders {
		if holder.Domain != inst.Domain {
			log.Errorf("Email held by %s, not given to %s", holder.Domain, inst.Domain)
			return fmt.Errorf("b2b.member.updated: %w: %s", instance.ErrEmailTaken, holder.Domain)
		}
	}

	settings, err := inst.SettingsDocument()
	if err != nil {
		return err
	}
	settings.M["email"] = given
	if err := lifecycle.Patch(inst, &lifecycle.Options{
		Email:          given,
		SettingsObj:    settings,
		EmailChangedAt: at,
	}); err != nil {
		return fmt.Errorf("b2b.member.updated: %w", err)
	}
	// Taken meanwhile, Patch leaves the instance email out: the message comes
	// back to finish it.
	if saved, err := lifecycle.GetInstance(inst.Domain); err != nil {
		return err
	} else if saved.Email != email {
		return fmt.Errorf("b2b.member.updated: email of %s not saved", inst.Domain)
	}
	log.Infof("Email changed as of %s", at)
	return nil
}
