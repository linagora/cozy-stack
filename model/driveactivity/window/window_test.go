package window

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/stretchr/testify/assert"
)

func TestOf(t *testing.T) {
	config.UseTestFile(t)
	inst := &instance.Instance{Domain: "alice.twake.local", ContextName: config.DefaultInstanceContext}
	contexts := config.GetConfig().Contexts
	t.Cleanup(func() { config.GetConfig().Contexts = contexts })
	setWindow := func(w interface{}) {
		config.GetConfig().Contexts = map[string]interface{}{
			config.DefaultInstanceContext: map[string]interface{}{
				"drive_activity": map[string]interface{}{"window": w},
			},
		}
	}

	t.Run("IsTheSettingOfTheContext", func(t *testing.T) {
		setWindow("5s")
		assert.Equal(t, 5*time.Second, Of(inst))
	})

	t.Run("IsTheDefaultWithoutAValidSetting", func(t *testing.T) {
		config.GetConfig().Contexts = nil
		assert.Equal(t, Default, Of(inst))
		setWindow("soon")
		assert.Equal(t, Default, Of(inst))
		setWindow("-1s")
		assert.Equal(t, Default, Of(inst))
	})
}
