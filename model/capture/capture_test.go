package capture

import (
	"slices"
	"testing"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/stretchr/testify/assert"
)

func wantsAll(Event) bool { return true }

func TestConsumersReceiveOnlyWhatTheyWant(t *testing.T) {
	savedConsumers := consumers
	t.Cleanup(func() { consumers = savedConsumers })
	received := map[string][]Action{}
	listen := func(name string, wanted ...Action) registration {
		return registration{
			wants:   func(e Event) bool { return slices.Contains(wanted, e.Action) },
			consume: func(_ *instance.Instance, e Event) { received[name] = append(received[name], e.Action) },
		}
	}
	consumers = []registration{listen("writes", Created, Updated), listen("updates", Updated)}

	inst := &instance.Instance{Domain: "alice.example.net"}
	for _, action := range []Action{"opened", Created, Updated} {
		Record(inst, Event{Action: action})
	}
	assert.Equal(t, map[string][]Action{
		"writes":  {Created, Updated},
		"updates": {Updated},
	}, received)
}

func TestPanicStopsNobody(t *testing.T) {
	savedConsumers := consumers
	t.Cleanup(func() { consumers = savedConsumers })
	var received []Action
	consumers = []registration{
		{func(Event) bool { panic("broken filter") }, func(*instance.Instance, Event) {}},
		{wantsAll, func(*instance.Instance, Event) { panic("broken consumer") }},
		{wantsAll, func(_ *instance.Instance, e Event) { received = append(received, e.Action) }},
	}

	inst := &instance.Instance{Domain: "alice.example.net"}
	Record(inst, Event{Action: Created})
	Record(inst, Event{Action: Updated})
	assert.Equal(t, []Action{Created, Updated}, received)
}
