// Package instancepatch applies instance updates with their sharing and banner effects.
package instancepatch

import (
	"github.com/cozy/cozy-stack/model/banner"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/sharing"
)

// Apply updates the instance and its settings.
func Apply(inst *instance.Instance, opts *lifecycle.Options) error {
	return lifecycle.Patch(inst, opts, sharing.AskReupload, banner.RefreshForInstance)
}
