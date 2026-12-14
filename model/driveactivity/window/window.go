// Package window reads how long the changes of a drive are grouped before they
// are published: the digest of shared drives (ADR 010) and the updates of a
// file of a personal drive share it, so that a context sets one delay for both.
package window

import (
	"time"

	"github.com/cozy/cozy-stack/model/instance"
)

// Default is the window of a context that sets none.
const Default = 30 * time.Second

// Of returns the window of the context of the instance, the setting
// drive_activity.window.
func Of(inst *instance.Instance) time.Duration {
	settings, ok := inst.SettingsContext()
	if !ok {
		return Default
	}
	cfg, _ := settings["drive_activity"].(map[string]interface{})
	w, _ := cfg["window"].(string)
	if d, err := time.ParseDuration(w); err == nil && d > 0 {
		return d
	}
	return Default
}
