package rabbitmq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/cozy/cozy-stack/model/banner"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/pkg/config/config"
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

// latestVersionTTL outlives the daily republication of the states by far, and
// lets the keys of the deleted organizations and members go.
const latestVersionTTL = 30 * 24 * time.Hour

// isLatest reports whether a version is above the highest one handled for
// key, a pool or a member. An instance does not store a state that changes
// nothing but the version, so its stored version alone would let a delayed
// older state apply. The highest versions are in the cache, shared by the
// stacks: without it, or once a key is evicted, the stored versions are the
// floor again.
func (h *QuotaStatesHandler) isLatest(key string, version int64) bool {
	raw, ok := config.GetConfig().CacheStorage.Get("quota-states:" + key)
	if !ok {
		return true
	}
	latest, err := strconv.ParseInt(string(raw), 10, 64)
	return err != nil || version > latest
}

// handled is only called for a version isLatest let through, by the single
// active consumer of the queue.
func (h *QuotaStatesHandler) handled(key string, version int64) {
	config.GetConfig().CacheStorage.Set("quota-states:"+key, []byte(strconv.FormatInt(version, 10)), latestVersionTTL)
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
// member state on the member's instance, with the member's usage in their
// database. A state for no instance here, or older than one handled, or read
// while no context sets quota_states.enabled, is acked.
func (h *QuotaStatesHandler) Handle(ctx context.Context, d amqp.Delivery) error {
	// The queue is consumed even then, so that turning every context off
	// does not leave it growing with no consumer.
	if !instance.QuotaStatesEnabledInAnyContext() {
		return nil
	}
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
		key := "pool:" + data.Pool.OrganizationID
		if !h.isLatest(key, state.Version) {
			return nil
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
		if len(errs) > 0 {
			return errors.Join(errs...)
		}
		h.handled(key, state.Version)
		return nil
	case RoutingKeyQuotaMemberChanged:
		if data.Member.WorkplaceFqdn == "" {
			return nil
		}
		key := "member:" + data.Member.WorkplaceFqdn
		if !h.isLatest(key, state.Version) {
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
		if err := storeQuotaState(inst, true, state); err != nil {
			return fmt.Errorf("quota states: member version %d on %s: %w", state.Version, inst.Domain, err)
		}
		if inst.QuotaStatesSettings().Enabled {
			if err := inst.SetPersonalUsage(data.UsedBytes, state.Version); err != nil {
				return fmt.Errorf("quota states: member usage version %d on %s: %w", state.Version, inst.Domain, err)
			}
		}
		h.handled(key, state.Version)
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
		// The banners follow the levels and the pool limit, not the member limit.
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
