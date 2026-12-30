package realtime

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

// A websocket closes its Subscriber in one goroutine while another one is
// handling a SUBSCRIBE: no panic, and no closed subscriber left in the hub.
func TestSubscriberCloseVsSubscribe(t *testing.T) {
	h := newMemHub()
	const doctype = "io.cozy.files"
	const rounds = 1000

	var panics atomic.Int64
	var lastPanic atomic.Value
	subs := make([]*Subscriber, 0, rounds)
	for i := 0; i < rounds; i++ {
		sub := h.Subscriber(testingDB)
		subs = append(subs, sub)
		start := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() {
				if r := recover(); r != nil {
					panics.Add(1)
					lastPanic.Store(fmt.Sprint(r))
				}
			}()
			<-start
			sub.Subscribe(doctype)
		}()
		close(start)
		sub.Close()
		<-done
	}

	// Let the hub goroutines finish before looking for leaked subscribers.
	leaked, topicLeft := 0, false
	for wait := 0; wait < 200; wait++ {
		time.Sleep(10 * time.Millisecond)
		h.Lock()
		leaked = 0
		for _, sub := range subs {
			if _, ok := h.bySubscribers[sub]; ok {
				leaked++
			}
		}
		_, topicLeft = h.topics[topicKey(testingDB, doctype)]
		h.Unlock()
		if leaked == 0 && !topicLeft {
			break
		}
	}
	if n := panics.Load(); n > 0 {
		t.Errorf("Subscribe panicked %d times out of %d (%v)", n, rounds, lastPanic.Load())
	}
	if leaked > 0 || topicLeft {
		t.Errorf("%d closed subscribers out of %d still in the hub (topic left: %v)", leaked, rounds, topicLeft)
	}
}

// Close must not wait for a Subscribe in flight before closing running: that
// Subscribe can be waiting for the hub lock, held by a hub goroutine that
// waits for a topic blocked on this subscriber's full channel.
func TestSubscriberCloseWithFullChannelDoesNotDeadlock(t *testing.T) {
	h := newMemHub()
	const doctype = "io.cozy.files"
	sub := h.Subscriber(testingDB)
	sub.Subscribe(doctype)

	// Fill the channel, then block the topic on one more event.
	for i := 0; i <= cap(sub.Channel); i++ {
		h.Publish(testingDB, EventCreate, &testDoc{doctype: doctype, id: fmt.Sprint(i)}, nil)
	}
	h.RLock()
	it := h.topics[topicKey(testingDB, doctype)]
	h.RUnlock()
	waitFor(t, func() bool { return len(sub.Channel) == cap(sub.Channel) && len(it.broadcast) == 0 })

	// A hub goroutine takes the hub lock and waits for the blocked topic.
	h.Subscriber(testingDB).Subscribe(doctype)
	subscribed := make(chan struct{})
	go func() {
		defer close(subscribed)
		sub.Subscribe("io.cozy.other") // waits for the hub lock
	}()
	time.Sleep(50 * time.Millisecond)

	closed := make(chan struct{})
	go func() {
		defer close(closed)
		sub.Close()
	}()
	for _, ch := range []chan struct{}{closed, subscribed} {
		select {
		case <-ch:
		case <-time.After(5 * time.Second):
			t.Fatal("deadlock: Close or Subscribe did not return")
		}
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not reached")
}
