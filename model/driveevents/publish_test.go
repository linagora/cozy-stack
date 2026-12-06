package driveevents

import (
	"github.com/cozy/cozy-stack/pkg/config/config"
	"testing"
)

func TestDormantWorkerNeedsNoPublisher(t *testing.T) {
	if config.GetConfig() != nil {
		saved := config.GetConfig().PointerMimes
		config.GetConfig().PointerMimes = nil
		defer func() { config.GetConfig().PointerMimes = saved }()
	}
	if err := work(nil); err != nil {
		t.Fatal(err)
	}
	if err := Publish(nil, "", nil); err != nil {
		t.Fatal(err)
	}
}
