package capture

import (
	"runtime/debug"
	"sync"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
)

// A Consumer is called in the request, for each event it wants, so several
// requests can call it at the same time. It does one cheap write (Redis or
// memory), never fails the request, and logs its own errors. A consumer that
// must not lose an event, as one that publishes it on RabbitMQ, may push a job
// instead: one CouchDB write.
type Consumer func(inst *instance.Instance, e Event)

type registration struct {
	wants   func(Event) bool
	consume Consumer
}

var (
	consumersMu sync.RWMutex
	consumers   []registration
)

// Register adds a consumer. It is called when the stack starts. wants is called
// like the consumer, reads only the event and does no I/O.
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
		giveSafely(r, inst, e)
	}
}

func registered() []registration {
	consumersMu.RLock()
	defer consumersMu.RUnlock()
	return consumers
}

// giveSafely keeps the request running when a consumer or its filter panics.
func giveSafely(r registration, inst *instance.Instance, e Event) {
	defer func() {
		if rec := recover(); rec != nil {
			inst.Logger().WithNamespace("capture").
				Errorf("[panic] %v: %s", rec, debug.Stack())
		}
	}()
	if r.wants(e) {
		r.consume(inst, e)
	}
}
