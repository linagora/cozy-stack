package rabbitmq

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/cozy/cozy-stack/model/instance"
)

const docsEventsQueuePrefix = "twake-docs-side-service.drive-events."

var (
	docsOrganizationID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

	// ErrDocsEventNotAuthorized means the trusted origin and authorized organization do not match.
	ErrDocsEventNotAuthorized = errors.New("docs event organization is not authorized")
	// ErrInvalidDocsEvent means the event or its organization cannot be encoded for delivery.
	ErrInvalidDocsEvent = errors.New("invalid docs event")
	// ErrDocsEventPublish means the broker transport failed without a confirmed delivery.
	ErrDocsEventPublish = errors.New("docs event broker transport failed")
)

// PublishDocsEvent sends an already authorized Drive event to the Docs service.
// The caller must pass the affected instance and the service's independently
// authorized organization, not values taken from the event or a client request.
// Allocate the event ID once and reuse the event on retry; a missing confirm
// does not prove the broker missed the message.
func (s *RabbitMQService) PublishDocsEvent(ctx context.Context, origin *instance.Instance, authorizedOrg string, event CloudEvent) error {
	if origin == nil || authorizedOrg == "" || origin.OrgID != authorizedOrg ||
		(event.TwakeOrg != "" && event.TwakeOrg != authorizedOrg) {
		return ErrDocsEventNotAuthorized
	}
	queue := docsEventsQueuePrefix + authorizedOrg
	// AMQP routing keys and message IDs are short strings (255 bytes).
	if len(queue) > 255 || !docsOrganizationID.MatchString(authorizedOrg) ||
		len(event.ID) > 255 || !utf8.ValidString(event.ID) || strings.TrimSpace(event.ID) == "" ||
		strings.TrimSpace(event.Type) == "" {
		return ErrInvalidDocsEvent
	}

	// Do not fall back to another deployment's broker.
	manager := s.Managers[origin.ContextName]
	if origin.ContextName == "" || manager == nil {
		return ErrManagerNotFound
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	event.SpecVersion = "1.0"
	event.Source = "twake://drive"
	event.TwakeOrg = authorizedOrg
	body, err := json.Marshal(event)
	if err != nil {
		return ErrInvalidDocsEvent
	}

	// The default exchange routes only to the exact queue name. In particular
	// no binding on the global activity exchange can receive this publish.
	req := PublishRequest{RoutingKey: queue, MessageID: event.ID}
	err = manager.publish(ctx, req, body)
	// Never propagate broker error text or routing details into caller logs.
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrPublishReturned):
		return ErrPublishReturned
	case errors.Is(err, ErrPublishNacked):
		return ErrPublishNacked
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	default:
		return ErrDocsEventPublish
	}
}
