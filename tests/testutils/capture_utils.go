package testutils

import (
	"sync"
	"testing"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/instance"
)

// CaptureEvents listens to the capture, and returns a function that gives the
// events of the instance since its last call. The listener stays until the end
// of the test binary.
func CaptureEvents(inst *instance.Instance) func(t *testing.T) []capture.Event {
	var mu sync.Mutex
	var received []capture.Event
	domain := inst.Domain
	wantsAll := func(capture.Event) bool { return true }
	capture.Register(wantsAll, func(inst *instance.Instance, e capture.Event) {
		if inst.Domain != domain {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		received = append(received, e)
	})
	return func(t *testing.T) []capture.Event {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		events := received
		received = nil
		return events
	}
}
