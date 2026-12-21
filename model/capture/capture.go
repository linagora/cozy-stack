package capture

import (
	"runtime/debug"
	"sync"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
)

// A Consumer is called in the request, for each event it wants. It does one
// cheap write (Redis or memory), never fails the request, and logs its own
// errors. A consumer that groups the events in a window also schedules its
// flush, one CouchDB write per window. A consumer that must not lose an event,
// as one that publishes it on RabbitMQ, may push a job instead: one CouchDB
// write.
type Consumer func(inst *instance.Instance, e Event)

type registration struct {
	wants   func(Event) bool
	consume Consumer
}

var (
	consumersMu sync.RWMutex
	consumers   []registration
)

// Register adds a consumer. It is called when the stack starts. wants reads
// only the event and does no I/O.
func Register(wants func(Event) bool, consumer Consumer) {
	consumersMu.Lock()
	defer consumersMu.Unlock()
	consumers = append(consumers, registration{wants, consumer})
}

// Record gives an event to the consumers that want it. It is called once the
// action has succeeded, where the person who acts is known. It is best-effort.
func Record(inst *instance.Instance, e Event) {
	e.Time = time.Now()
	for _, r := range registered() {
		if r.wants(e) {
			consumeSafely(r.consume, inst, e)
		}
	}
}

func registered() []registration {
	consumersMu.RLock()
	defer consumersMu.RUnlock()
	return consumers
}

// consumeSafely keeps the request running when a consumer panics.
func consumeSafely(consume Consumer, inst *instance.Instance, e Event) {
	defer func() {
		if r := recover(); r != nil {
			inst.Logger().WithNamespace("capture").
				Errorf("[panic] %v: %s", r, debug.Stack())
		}
	}()
	consume(inst, e)
}
