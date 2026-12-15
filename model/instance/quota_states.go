package instance

import (
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/go-viper/mapstructure/v2"
)

// The Twake Quota levels the stack acts on. The others are "ok" and "warning".
const (
	QuotaLevelCritical = "critical"
	QuotaLevelExceeded = "exceeded"
)

// QuotaStates are the latest pool and member states Twake Quota published for
// the instance. Only the stack.quota.states consumer writes them.
type QuotaStates struct {
	// Pool is the state of the organization's pool, on each of its instances.
	Pool *QuotaState `json:"pool,omitempty"`
	// Member is the state of the member, on their own instance.
	Member *QuotaState `json:"member,omitempty"`
}

// QuotaState is a pool or member state.
type QuotaState struct {
	Level string `json:"level"`
	// Limit is in bytes, zero without a limit.
	Limit   int64 `json:"limit,omitempty"`
	Version int64 `json:"version"`
}

// PersonalUsage is the member's usage across the apps, in bytes, from their
// latest Twake Quota state. It is kept in their database, not on the instance
// document: the usage moves with every report, and the updaters of the
// instance that write it late would hit conflicts.
type PersonalUsage struct {
	DocRev  string `json:"_rev,omitempty"`
	Used    int64  `json:"used"`
	Version int64  `json:"version"`
}

func (u *PersonalUsage) ID() string         { return consts.PersonalUsageID }
func (u *PersonalUsage) Rev() string        { return u.DocRev }
func (u *PersonalUsage) DocType() string    { return consts.Settings }
func (u *PersonalUsage) Clone() couchdb.Doc { cloned := *u; return &cloned }
func (u *PersonalUsage) SetID(_ string)     {}
func (u *PersonalUsage) SetRev(rev string)  { u.DocRev = rev }

// PersonalUsage returns the member's usage stored by SetPersonalUsage, or a
// not found error.
func (i *Instance) PersonalUsage() (*PersonalUsage, error) {
	var usage PersonalUsage
	if err := couchdb.GetDoc(i, consts.Settings, consts.PersonalUsageID, &usage); err != nil {
		return nil, err
	}
	return &usage, nil
}

// SetPersonalUsage stores the member's usage of a state newer than the stored
// one.
func (i *Instance) SetPersonalUsage(used, version int64) error {
	for {
		usage, err := i.PersonalUsage()
		if couchdb.IsNotFoundError(err) {
			usage, err = &PersonalUsage{}, nil
		}
		if err != nil {
			return err
		}
		if version <= usage.Version {
			return nil
		}
		usage.Used, usage.Version = used, version
		if usage.DocRev == "" {
			err = couchdb.CreateNamedDocWithDB(i, usage)
		} else {
			err = couchdb.UpdateDoc(i, usage)
		}
		if !couchdb.IsConflictError(err) {
			return err
		}
	}
}

// QuotaStatesSettings is the quota_states block of a context's settings.
type QuotaStatesSettings struct {
	// Enabled stores the states on the instances, and once the pool has a
	// limit, takes the quota banners from them and serves the member's
	// figures on GET /settings/personal-usage.
	Enabled bool `mapstructure:"enabled"`
	// RefuseWrites refuses the writes while the pool or the member is
	// exceeded. It needs Enabled.
	RefuseWrites bool `mapstructure:"refuse_writes"`
}

// QuotaStatesSettings returns the quota_states block of the instance's
// context. A missing or malformed block leaves it off.
func (i *Instance) QuotaStatesSettings() QuotaStatesSettings {
	ctxSettings, _ := i.SettingsContext()
	return quotaStatesSettingsOf(ctxSettings)
}

func quotaStatesSettingsOf(ctxSettings interface{}) QuotaStatesSettings {
	var settings QuotaStatesSettings
	m, _ := ctxSettings.(map[string]interface{})
	if mapstructure.Decode(m["quota_states"], &settings) != nil {
		return QuotaStatesSettings{}
	}
	return settings
}

// QuotaStatesEnabledInAnyContext reports whether a context of the config sets
// quota_states.enabled.
func QuotaStatesEnabledInAnyContext() bool {
	for _, ctxSettings := range config.GetConfig().Contexts {
		if quotaStatesSettingsOf(ctxSettings).Enabled {
			return true
		}
	}
	return false
}

// FollowedQuotaStates returns the states the instance follows, with a Pool:
// in a context that turns them on, once the pool has a limit. It is nil
// otherwise, and the disk quota of the instance applies as before.
func (i *Instance) FollowedQuotaStates() *QuotaStates {
	if i.QuotaStates.Pool == nil || i.QuotaStates.Pool.Limit <= 0 || !i.QuotaStatesSettings().Enabled {
		return nil
	}
	return &i.QuotaStates
}

// Exceeded reports whether the pool or the member is exceeded.
func (s *QuotaStates) Exceeded() bool {
	return s.Pool.Level == QuotaLevelExceeded || s.Member != nil && s.Member.Level == QuotaLevelExceeded
}

// WritesRefused implements vfs.DiskThresholder: while the pool or the member
// is exceeded, in a context that refuses the writes, no write is allowed.
func (i *Instance) WritesRefused() bool {
	states := i.FollowedQuotaStates()
	return states != nil && states.Exceeded() && i.QuotaStatesSettings().RefuseWrites
}

// SetQuotaState stores the state of the pool, or of the member, in place of
// the stored one. It returns the stored one, and false without changing
// anything for a state that is not newer, or that changes nothing but the
// version, so that a state published again does not rewrite the instance. The
// consumer drops the delayed older states before that (QuotaStatesHandler).
func (i *Instance) SetQuotaState(member bool, fresh QuotaState) (*QuotaState, bool) {
	stored := &i.QuotaStates.Pool
	if member {
		stored = &i.QuotaStates.Member
	}
	previous := *stored
	if previous != nil {
		same := fresh
		same.Version = previous.Version
		if fresh.Version <= previous.Version || same == *previous {
			return previous, false
		}
	}
	*stored = &fresh
	return previous, true
}
