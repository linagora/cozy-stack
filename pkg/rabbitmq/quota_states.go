package rabbitmq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/cozy/cozy-stack/model/banner"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

// QuotaStatesHandler keeps the latest pool and member states Twake Quota
// publishes on the quota exchange, on the instances whose context sets
// quota_states.enabled.
type QuotaStatesHandler struct{}

// NewQuotaStatesHandler creates a new quota states handler.
func NewQuotaStatesHandler() *QuotaStatesHandler {
	return &QuotaStatesHandler{}
}

// QuotaStateMessage is a com.twake.quota.pool.changed.v1 or
// com.twake.quota.member.changed.v1 CloudEvent, in structured JSON mode, with
// the fields the stack reads.
type QuotaStateMessage struct {
	Data struct {
		Pool struct {
			OrganizationID string `json:"organizationId"`
		} `json:"pool"`
		Member struct {
			OrganizationID string `json:"organizationId"`
			WorkplaceFqdn  string `json:"workplaceFqdn"`
		} `json:"member"`
		// LimitBytes is null without a limit, read as zero.
		LimitBytes int64  `json:"limitBytes"`
		UsedBytes  int64  `json:"usedBytes"`
		Level      string `json:"level"`
		Version    int64  `json:"version"`
	} `json:"data"`
}

// Handle stores a pool state on every instance of the organization, and a
// member state on the member's instance. A state for no instance here is
// acked.
func (h *QuotaStatesHandler) Handle(ctx context.Context, d amqp.Delivery) error {
	var event QuotaStateMessage
	if err := json.Unmarshal(d.Body, &event); err != nil {
		return fmt.Errorf("quota states: %w: %w", ErrMalformed, err)
	}
	data := event.Data
	if !slices.Contains([]string{"ok", "warning", instance.QuotaLevelCritical, instance.QuotaLevelExceeded}, data.Level) || data.Version <= 0 {
		return fmt.Errorf("quota states: %w: level %q, version %d", ErrMalformed, data.Level, data.Version)
	}
	state := instance.QuotaState{Level: data.Level, Limit: data.LimitBytes, Version: data.Version}

	switch d.RoutingKey {
	case RoutingKeyQuotaPoolChanged:
		if data.Pool.OrganizationID == "" {
			return fmt.Errorf("quota states: %w: pool without organizationId", ErrMalformed)
		}
		list, err := lifecycle.ListOrgInstancesByID(data.Pool.OrganizationID)
		if err != nil {
			return fmt.Errorf("quota states: list the instances of %s: %w", data.Pool.OrganizationID, err)
		}
		// Every instance is tried, and a redelivery skips the ones done.
		var errs []error
		for _, inst := range list {
			if err := storeQuotaState(inst, false, state); err != nil {
				errs = append(errs, fmt.Errorf("quota states: pool version %d on %s: %w", state.Version, inst.Domain, err))
			}
		}
		return errors.Join(errs...)
	case RoutingKeyQuotaMemberChanged:
		if data.Member.WorkplaceFqdn == "" {
			return nil
		}
		inst, err := lifecycle.GetInstance(data.Member.WorkplaceFqdn)
		if errors.Is(err, instance.ErrNotFound) {
			log.Infof("quota states: no instance %s, member state ignored", data.Member.WorkplaceFqdn)
			return nil
		}
		if err != nil {
			return fmt.Errorf("quota states: get instance %s: %w", data.Member.WorkplaceFqdn, err)
		}
		if data.Member.OrganizationID != inst.OrgID {
			log.Warnf("quota states: member state of %s for organization %q, not %q: ignored", inst.Domain, data.Member.OrganizationID, inst.OrgID)
			return nil
		}
		state.Used = data.UsedBytes
		if err := storeQuotaState(inst, true, state); err != nil {
			return fmt.Errorf("quota states: member version %d on %s: %w", state.Version, inst.Domain, err)
		}
		return nil
	default:
		return fmt.Errorf("quota states: %w: routing key %s", ErrMalformed, d.RoutingKey)
	}
}

// storeQuotaState stores a state on an instance whose context turns the
// states on, and refreshes its banners when they can change. When the
// instance stops refusing the writes, it asks the instances it shares with to
// send again the files it refused, as a raised disk quota does.
func storeQuotaState(inst *instance.Instance, member bool, state instance.QuotaState) error {
	for {
		if !inst.QuotaStatesSettings().Enabled {
			return nil
		}
		wasRefused := inst.WritesRefused()
		previous, ok := inst.SetQuotaState(member, state)
		if !ok {
			return nil
		}
		err := instance.Update(inst)
		if couchdb.IsConflictError(err) {
			if inst, err = lifecycle.GetInstance(inst.Domain); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		// The banners follow the levels and the pool limit, not the usage.
		bannersChange := previous == nil || previous.Level != state.Level || !member && previous.Limit != state.Limit
		if bannersChange {
			banner.RefreshQuota(inst.Domain)
		}
		if wasRefused && !inst.WritesRefused() && lifecycle.AskReupload != nil {
			go func(inst *instance.Instance) {
				if err := lifecycle.AskReupload(inst); err != nil {
					inst.Logger().WithNamespace("rabbitmq").Warnf("sharing.AskReupload failed with %s", err)
				}
			}(inst.Clone().(*instance.Instance))
		}
		return nil
	}
}
