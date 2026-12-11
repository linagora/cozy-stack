package instance_test

import (
	"encoding/json"
	"testing"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/stretchr/testify/assert"
)

func TestQuotaStates(t *testing.T) {
	t.Run("version ordering", func(t *testing.T) {
		inst := &instance.Instance{}
		_, ok := inst.SetQuotaState(false, instance.QuotaState{Level: "critical", Limit: 100, Version: 5})
		assert.True(t, ok, "first state")
		_, ok = inst.SetQuotaState(false, instance.QuotaState{Level: "exceeded", Limit: 100, Version: 4})
		assert.False(t, ok, "older version")
		_, ok = inst.SetQuotaState(false, instance.QuotaState{Level: "exceeded", Limit: 100, Version: 5})
		assert.False(t, ok, "same version")
		_, ok = inst.SetQuotaState(false, instance.QuotaState{Level: "critical", Limit: 100, Version: 6})
		assert.False(t, ok, "newer version, same content")
		stored, ok := inst.SetQuotaState(false, instance.QuotaState{Level: "exceeded", Limit: 100, Version: 7})
		assert.True(t, ok, "newer version, new content")
		assert.Equal(t, "critical", stored.Level)
		assert.Equal(t, instance.QuotaState{Level: "exceeded", Limit: 100, Version: 7}, *inst.QuotaStates.Pool)
		assert.Nil(t, inst.QuotaStates.Member)

		_, ok = inst.SetQuotaState(true, instance.QuotaState{Level: "ok", Limit: 10, Used: 1, Version: 1})
		assert.True(t, ok, "the member has its own version")
		_, ok = inst.SetQuotaState(true, instance.QuotaState{Level: "ok", Limit: 10, Used: 2, Version: 2})
		assert.True(t, ok, "the usage of a member is content")
	})

	t.Run("no field without states", func(t *testing.T) {
		doc, err := json.Marshal(&instance.Instance{Domain: "alice.twake.app"})
		assert.NoError(t, err)
		assert.NotContains(t, string(doc), "quota_states")
	})
}
