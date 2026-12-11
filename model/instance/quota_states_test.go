package instance_test

import (
	"encoding/json"
	"testing"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/stretchr/testify/assert"
)

func TestQuotaStates(t *testing.T) {
	config.UseTestFile(t)
	conf := config.GetConfig()
	previous := conf.Contexts
	t.Cleanup(func() { conf.Contexts = previous })
	conf.Contexts = map[string]interface{}{
		"refuse":  map[string]interface{}{"quota_states": map[string]interface{}{"enabled": true, "refuse_writes": true}},
		"display": map[string]interface{}{"quota_states": map[string]interface{}{"enabled": true}},
		"off":     map[string]interface{}{"quota_states": map[string]interface{}{"enabled": false, "refuse_writes": true}},
	}

	t.Run("version ordering", func(t *testing.T) {
		inst := &instance.Instance{}
		_, ok := inst.SetQuotaState(false, instance.QuotaState{Level: "critical", Limit: 100, Version: 5})
		assert.True(t, ok, "first state")
		_, ok = inst.SetQuotaState(false, instance.QuotaState{Level: "exceeded", Limit: 100, Version: 4})
		assert.False(t, ok, "older version")
		_, ok = inst.SetQuotaState(false, instance.QuotaState{Level: "exceeded", Limit: 100, Version: 5})
		assert.False(t, ok, "same version")
		_, ok = inst.SetQuotaState(false, instance.QuotaState{Level: "critical", Limit: 100, Version: 6})
		assert.True(t, ok, "newer version, same content")
		stored, ok := inst.SetQuotaState(false, instance.QuotaState{Level: "exceeded", Limit: 100, Version: 7})
		assert.True(t, ok, "newer version, new content")
		assert.Equal(t, "critical", stored.Level)
		assert.Equal(t, instance.QuotaState{Level: "exceeded", Limit: 100, Version: 7}, *inst.QuotaStates.Pool)
		assert.Nil(t, inst.QuotaStates.Member)

		_, ok = inst.SetQuotaState(false, instance.QuotaState{Level: "exceeded", Limit: 100, Version: 9})
		assert.True(t, ok, "newer version, same content")
		_, ok = inst.SetQuotaState(false, instance.QuotaState{Level: "critical", Limit: 100, Version: 8})
		assert.False(t, ok, "a delayed state older than the stored one")
		assert.Equal(t, instance.QuotaState{Level: "exceeded", Limit: 100, Version: 9}, *inst.QuotaStates.Pool)

		_, ok = inst.SetQuotaState(true, instance.QuotaState{Level: "ok", Limit: 10, Used: 1, Version: 1})
		assert.True(t, ok, "the member has its own version")
		_, ok = inst.SetQuotaState(true, instance.QuotaState{Level: "ok", Limit: 10, Used: 2, Version: 2})
		assert.True(t, ok, "the usage of a member is content")
	})

	exceeded := &instance.QuotaState{Level: "exceeded", Limit: 100, Version: 1}
	for _, tc := range []struct {
		name             string
		context          string
		pool, member     *instance.QuotaState
		follows, refused bool
	}{
		{name: "pool exceeded", context: "refuse", pool: exceeded, follows: true, refused: true},
		{name: "member exceeded", context: "refuse", pool: &instance.QuotaState{Level: "critical", Limit: 100}, member: exceeded, follows: true, refused: true},
		{name: "pool critical", context: "refuse", pool: &instance.QuotaState{Level: "critical", Limit: 100}, member: &instance.QuotaState{Level: "ok", Limit: 10}, follows: true},
		{name: "pool without a limit", context: "refuse", pool: &instance.QuotaState{Level: "ok"}, member: exceeded},
		{name: "member state only", context: "refuse", member: exceeded},
		{name: "writes not refused", context: "display", pool: exceeded, follows: true},
		{name: "switch off", context: "off", pool: exceeded, member: exceeded},
		{name: "no block in the context", context: "no-such-context", pool: exceeded, member: exceeded},
		{name: "no states", context: "refuse"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst := &instance.Instance{ContextName: tc.context, QuotaStates: instance.QuotaStates{Pool: tc.pool, Member: tc.member}}
			assert.Equal(t, tc.follows, inst.FollowedQuotaStates() != nil)
			assert.Equal(t, tc.refused, inst.QuotaExceeded())
		})
	}

	t.Run("no field without states", func(t *testing.T) {
		doc, err := json.Marshal(&instance.Instance{Domain: "alice.twake.app"})
		assert.NoError(t, err)
		assert.NotContains(t, string(doc), "quota_states")
	})
}
