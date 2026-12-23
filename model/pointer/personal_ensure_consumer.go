package pointer

import (
	"context"
	"errors"
	"fmt"

	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	amqp "github.com/rabbitmq/amqp091-go"
)

var (
	errPersonalEnsureUnavailable = errors.New("personal ensure authority or applier unavailable")
	errPersonalEnsureApplication = errors.New("personal ensure application failed")
)

// personalEnsureConsumer is local to one delivery. The caller must bind each
// delivery to an independently authorized target and the applier for that
// target. The exchange and routing key select the command, not its authority.
type personalEnsureConsumer struct {
	authorizedApplication func(context.Context) (personalEnsureTarget, func(*Batch, *BatchItem) error, error)
}

var _ rabbitmq.Handler = personalEnsureConsumer{}

func (h personalEnsureConsumer) Handle(ctx context.Context, d amqp.Delivery) error {
	if d.Exchange != rabbitmq.ExchangeDrive || d.RoutingKey != RoutingKeyBatch {
		return fmt.Errorf("unsupported personal pointer command route: %w", rabbitmq.ErrMalformed)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if h.authorizedApplication == nil {
		return errPersonalEnsureUnavailable
	}
	target, apply, err := h.authorizedApplication(ctx)
	if err != nil || apply == nil || target.instance == "" || target.document == "" || target.app == "" || target.mime == "" {
		return errPersonalEnsureUnavailable
	}
	return handlePersonalEnsureBatch(d.Body, target, func(b *Batch, it *BatchItem) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := apply(b, it)
		// An application failure is not a wire error. A refusal joined
		// with another error must not hide an uncertain write either.
		if errors.Is(err, rabbitmq.ErrMalformed) || (errors.Is(err, errDefinitive) && !onlyDefinitiveRefusal(err)) {
			return errPersonalEnsureApplication
		}
		return err
	})
}

// A definitive refusal may carry context, but not a second cause.
func onlyDefinitiveRefusal(err error) bool {
	for err != nil {
		if err == errDefinitive {
			return true
		}
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			causes := joined.Unwrap()
			if len(causes) != 1 {
				return false
			}
			err = causes[0]
		} else {
			err = errors.Unwrap(err)
		}
	}
	return false
}
