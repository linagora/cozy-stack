package realtime

import (
	"sync"

	"github.com/cozy/cozy-stack/pkg/prefixer"
)

// Subscriber is used to subscribe to several doctypes
type Subscriber struct {
	prefixer.Prefixer
	Channel EventsChan
	mu      sync.Mutex // serializes the hub calls with Close
	hub     Hub
	running chan struct{}
	stop    sync.Once
}

// EventsChan is a chan of events
type EventsChan chan *Event

func newSubscriber(hub Hub, db prefixer.Prefixer) *Subscriber {
	return &Subscriber{
		Prefixer: db,
		Channel:  make(chan *Event, 100),
		hub:      hub,
		running:  make(chan struct{}),
	}
}

// Subscribe adds a listener for events on a whole doctype
func (sub *Subscriber) Subscribe(doctype string) {
	key := topicKey(sub, doctype)
	sub.withHub(func(h Hub) { h.subscribe(sub, key) })
}

// Unsubscribe removes a listener for events on a whole doctype
func (sub *Subscriber) Unsubscribe(doctype string) {
	key := topicKey(sub, doctype)
	sub.withHub(func(h Hub) { h.unsubscribe(sub, key) })
}

// Watch adds a listener for events for a specific document (doctype+id)
func (sub *Subscriber) Watch(doctype, id string) {
	key := topicKey(sub, doctype)
	sub.withHub(func(h Hub) { h.watch(sub, key, id) })
}

// Unwatch removes a listener for events for a specific document (doctype+id)
func (sub *Subscriber) Unwatch(doctype, id string) {
	key := topicKey(sub, doctype)
	sub.withHub(func(h Hub) { h.unwatch(sub, key, id) })
}

// Close will unsubscribe to all topics and the subscriber should no longer be
// used after that.
func (sub *Subscriber) Close() {
	// Close running before waiting for mu: a Subscribe holding mu can wait for
	// the hub lock, held by a goroutine waiting for a topic that is blocked on
	// sending to this subscriber.
	sub.stop.Do(func() { close(sub.running) })
	sub.mu.Lock()
	hub := sub.hub
	sub.hub = nil
	sub.mu.Unlock()
	if hub != nil {
		go hub.close(sub)
	}
}

func (sub *Subscriber) withHub(f func(h Hub)) {
	sub.mu.Lock()
	defer sub.mu.Unlock()
	if sub.hub != nil {
		f(sub.hub)
	}
}
