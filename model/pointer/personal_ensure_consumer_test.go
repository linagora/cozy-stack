package pointer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/require"
)

func TestPersonalEnsureConsumerHandle(t *testing.T) {
	const body = `{"app":"docs","mime":"application/x-docs","folder":"Docs","items":[
		{"op":"ensure","instance":"one.test","externalId":"doc","role":"owner","trashed":false,"name":"First","asOf":"2026-01-01T00:00:00Z"},
		{"op":"ensure","instance":"one.test","externalId":"doc","role":"owner","trashed":false,"name":"Last","asOf":"2026-01-01T00:00:00Z"}]}`
	interrupted := errors.New("uncertain application result")
	for _, tc := range []struct {
		name            string
		alterDelivery   func(*amqp.Delivery)
		omitAuthority   bool
		omitApplier     bool
		authorityErr    error
		cancelAdmission bool
		applyErr        error
		wantErr         error
		wantNames       []string
	}{
		{name: "authorized batch", wantNames: []string{"First", "Last"}},
		{
			name: "wrong exchange",
			alterDelivery: func(d *amqp.Delivery) {
				d.Exchange = "activity"
			},
			wantErr: rabbitmq.ErrMalformed,
		},
		{
			name: "describe is not supported",
			alterDelivery: func(d *amqp.Delivery) {
				d.RoutingKey = RoutingKeyDescribe
			},
			wantErr: rabbitmq.ErrMalformed,
		},
		{
			name: "invalid envelope",
			alterDelivery: func(d *amqp.Delivery) {
				d.Body = []byte(`{"app":"docs"}`)
			},
			wantErr: rabbitmq.ErrMalformed,
		},
		{name: "no authority", omitAuthority: true, wantErr: errPersonalEnsureUnavailable},
		{name: "no applier", omitApplier: true, wantErr: errPersonalEnsureUnavailable},
		{name: "authority unknown", authorityErr: rabbitmq.ErrMalformed, wantErr: errPersonalEnsureUnavailable},
		{
			name: "last item outside the mandate",
			alterDelivery: func(d *amqp.Delivery) {
				d.Body = []byte(strings.Replace(body, `"externalId":"doc","role":"owner","trashed":false,"name":"Last"`,
					`"externalId":"other","role":"owner","trashed":false,"name":"Last"`, 1))
			},
			wantErr: errOutsidePersonalEnsureScope,
		},
		{name: "cancelled before application", cancelAdmission: true, wantErr: context.Canceled},
		{name: "wrapped permanent item refusal is handled", applyErr: fmt.Errorf("destination refused: %w", errDefinitive), wantNames: []string{"First", "Last"}},
		{name: "single-cause joined refusal is handled", applyErr: errors.Join(errDefinitive, nil), wantNames: []string{"First", "Last"}},
		{name: "application error stays retryable", applyErr: interrupted, wantErr: interrupted, wantNames: []string{"First", "Last"}},
		{
			name:      "uncertain effect joined with refusal is not handled",
			applyErr:  fmt.Errorf("apply: %w", errors.Join(errDefinitive, interrupted)),
			wantErr:   errPersonalEnsureApplication,
			wantNames: []string{"First", "Last"},
		},
		{
			name:      "application cannot classify delivery as malformed",
			applyErr:  errors.Join(interrupted, rabbitmq.ErrMalformed),
			wantErr:   errPersonalEnsureApplication,
			wantNames: []string{"First", "Last"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			d := amqp.Delivery{Exchange: rabbitmq.ExchangeDrive, RoutingKey: RoutingKeyBatch, Body: []byte(body)}
			if tc.alterDelivery != nil {
				tc.alterDelivery(&d)
			}
			var names []string
			var h rabbitmq.Handler = personalEnsureConsumer{}
			if !tc.omitAuthority {
				h = personalEnsureConsumer{authorizedApplication: func(context.Context) (personalEnsureTarget, func(*Batch, *BatchItem) error, error) {
					target := personalEnsureTarget{instance: "one.test", document: "doc", app: "docs", mime: "application/x-docs"}
					if tc.cancelAdmission {
						cancel()
					}
					if tc.omitApplier {
						return target, nil, nil
					}
					return target, func(_ *Batch, item *BatchItem) error {
						names = append(names, item.Name)
						if item.Name == "First" {
							return tc.applyErr
						}
						return nil
					}, tc.authorityErr
				}}
			}
			err := h.Handle(ctx, d)
			require.ErrorIs(t, err, tc.wantErr)
			if tc.wantErr != rabbitmq.ErrMalformed {
				require.NotErrorIs(t, err, rabbitmq.ErrMalformed)
			}
			require.Equal(t, tc.wantNames, names)
		})
	}
}

func TestPersonalEnsureQueueIsDisabledByDefault(t *testing.T) {
	svc := new(rabbitmq.RabbitMQService)
	specs := svc.BuildExchangeSpecs([]config.RabbitExchange{{
		Name: rabbitmq.ExchangeDrive,
		Kind: "topic",
		Queues: []config.RabbitQueue{{
			Name: Queue, Bindings: []string{RoutingKeyBatch}, Declare: true,
		}},
	}})
	require.Len(t, specs, 1)
	require.Empty(t, specs[0].Queues)
}
