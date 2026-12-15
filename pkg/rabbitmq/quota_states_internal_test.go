package rabbitmq

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func handleQuotaState(routingKey, body string) error {
	return NewQuotaStatesHandler().Handle(context.Background(), amqp.Delivery{RoutingKey: routingKey, Body: []byte(body)})
}

func TestQuotaStatesHandler(t *testing.T) {
	config.UseTestFile(t)
	conf := config.GetConfig()
	previous := conf.Contexts
	t.Cleanup(func() { conf.Contexts = previous })
	conf.Contexts = map[string]interface{}{"on": map[string]interface{}{"quota_states": map[string]interface{}{"enabled": true}}}
	handle := handleQuotaState

	t.Run("malformed states are dead lettered", func(t *testing.T) {
		for name, body := range map[string]string{
			"not JSON":        `{`,
			"unknown level":   `{"data":{"pool":{"organizationId":"acme"},"level":"full","version":1}}`,
			"no version":      `{"data":{"pool":{"organizationId":"acme"},"level":"ok"}}`,
			"no organization": `{"data":{"pool":{},"level":"ok","version":1}}`,
		} {
			assert.ErrorIs(t, handle(RoutingKeyQuotaPoolChanged, body), ErrMalformed, name)
		}
		assert.ErrorIs(t, handle("quota.other", `{"data":{"level":"ok","version":1}}`), ErrMalformed)
	})

	t.Run("a member without instance is acked", func(t *testing.T) {
		assert.NoError(t, handle(RoutingKeyQuotaMemberChanged, `{"data":{"member":{"internalEmail":"alice@acme.com"},"level":"ok","version":1}}`))
	})

	t.Run("nothing is stored with the switch off", func(t *testing.T) {
		inst := &instance.Instance{ContextName: "no-such-context"}
		assert.NoError(t, storeQuotaState(inst, false, instance.QuotaState{Level: "exceeded", Limit: 100, Version: 1}))
		assert.Nil(t, inst.QuotaStates.Pool)
	})
}

func TestQuotaStatesOnInstances(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	_, err := couchdb.CheckStatus(context.Background())
	require.NoError(t, err, "requires CouchDB")
	conf := config.GetConfig()
	previous := conf.Contexts
	t.Cleanup(func() { conf.Contexts = previous })
	conf.Contexts = map[string]interface{}{
		"quota-on": map[string]interface{}{"quota_states": map[string]interface{}{"enabled": true}},
	}

	orgID := fmt.Sprintf("quota%d", time.Now().UnixNano())
	create := func(name, contextName string) string {
		inst, err := lifecycle.Create(&lifecycle.Options{Domain: name + "." + orgID + ".example", OrgID: orgID, ContextName: contextName})
		require.NoError(t, err)
		t.Cleanup(func() { _ = lifecycle.Destroy(inst.Domain) })
		return inst.Domain
	}
	on, off := create("on", "quota-on"), create("off", "quota-off")
	get := func(domain string) *instance.Instance {
		inst, err := instance.Get(domain)
		require.NoError(t, err)
		return inst
	}
	pool := func(level string, version int) error {
		return handleQuotaState(RoutingKeyQuotaPoolChanged, fmt.Sprintf(`{"data":{"pool":{"organizationId":%q},"limitBytes":100,"usedBytes":50,"level":%q,"version":%d}}`, orgID, level, version))
	}

	require.NoError(t, pool("critical", 1))
	assert.Equal(t, &instance.QuotaState{Level: "critical", Limit: 100, Version: 1}, get(on).QuotaStates.Pool)
	assert.Nil(t, get(off).QuotaStates.Pool, "switch off")

	rev := get(on).Rev()
	require.NoError(t, pool("critical", 3))
	assert.Equal(t, rev, get(on).Rev(), "a newer state with the same content does not rewrite the instance")
	require.NoError(t, pool("exceeded", 2))
	assert.Equal(t, &instance.QuotaState{Level: "critical", Limit: 100, Version: 1}, get(on).QuotaStates.Pool, "a delayed state older than one handled is dropped")

	// A stale copy of the instance conflicts, and is read again.
	stale := get(on)
	require.NoError(t, instance.Update(get(on)))
	require.NoError(t, storeQuotaState(stale, false, instance.QuotaState{Level: "exceeded", Limit: 100, Version: 4}))
	assert.Equal(t, &instance.QuotaState{Level: "exceeded", Limit: 100, Version: 4}, get(on).QuotaStates.Pool)

	member := fmt.Sprintf(`{"data":{"member":{"workplaceFqdn":"nobody.%s.example"},"level":"ok","version":1}}`, orgID)
	assert.NoError(t, handleQuotaState(RoutingKeyQuotaMemberChanged, member), "a member without instance here is acked")

	ofOrg := `{"data":{"member":{"organizationId":%q,"workplaceFqdn":%q},"limitBytes":10,"usedBytes":4,"level":"ok","version":1}}`
	require.NoError(t, handleQuotaState(RoutingKeyQuotaMemberChanged, fmt.Sprintf(ofOrg, "other-org", on)))
	assert.Nil(t, get(on).QuotaStates.Member, "a member state of another organization is dropped")
	require.NoError(t, handleQuotaState(RoutingKeyQuotaMemberChanged, fmt.Sprintf(ofOrg, orgID, on)))
	assert.Equal(t, &instance.QuotaState{Level: "ok", Limit: 10, Version: 1}, get(on).QuotaStates.Member)
	usage, err := get(on).PersonalUsage()
	require.NoError(t, err)
	assert.EqualValues(t, 4, usage.Used)

	rev = get(on).Rev()
	moved := `{"data":{"member":{"organizationId":%q,"workplaceFqdn":%q},"limitBytes":10,"usedBytes":%d,"level":"ok","version":%d}}`
	require.NoError(t, handleQuotaState(RoutingKeyQuotaMemberChanged, fmt.Sprintf(moved, orgID, on, 6, 3)))
	require.NoError(t, handleQuotaState(RoutingKeyQuotaMemberChanged, fmt.Sprintf(moved, orgID, on, 5, 2)))
	assert.Equal(t, rev, get(on).Rev(), "a usage change does not rewrite the instance")
	usage, err = get(on).PersonalUsage()
	require.NoError(t, err)
	assert.EqualValues(t, 6, usage.Used, "a delayed usage is dropped")
}

func TestQuotaStatesAskReupload(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	_, err := couchdb.CheckStatus(context.Background())
	require.NoError(t, err, "requires CouchDB")
	conf := config.GetConfig()
	previous, previousAsk := conf.Contexts, lifecycle.AskReupload
	t.Cleanup(func() { conf.Contexts, lifecycle.AskReupload = previous, previousAsk })
	conf.Contexts = map[string]interface{}{
		"quota-refuse": map[string]interface{}{"quota_states": map[string]interface{}{"enabled": true, "refuse_writes": true}},
	}
	asked := make(chan string, 10)
	lifecycle.AskReupload = func(inst *instance.Instance) error {
		asked <- inst.Domain
		return nil
	}
	next := func() string {
		select {
		case domain := <-asked:
			return domain
		case <-time.After(5 * time.Second):
			return "no call"
		}
	}

	orgID := fmt.Sprintf("reupload%d", time.Now().UnixNano())
	create := func(name string) string {
		inst, err := lifecycle.Create(&lifecycle.Options{Domain: name + "." + orgID + ".example", OrgID: orgID, ContextName: "quota-refuse"})
		require.NoError(t, err)
		t.Cleanup(func() { _ = lifecycle.Destroy(inst.Domain) })
		return inst.Domain
	}
	alice, bob := create("alice"), create("bob")
	pool := func(level string, version int) {
		require.NoError(t, handleQuotaState(RoutingKeyQuotaPoolChanged, fmt.Sprintf(`{"data":{"pool":{"organizationId":%q},"limitBytes":100,"usedBytes":50,"level":%q,"version":%d}}`, orgID, level, version)))
	}
	member := func(domain, level string, version int) {
		require.NoError(t, handleQuotaState(RoutingKeyQuotaMemberChanged, fmt.Sprintf(`{"data":{"member":{"organizationId":%q,"workplaceFqdn":%q},"limitBytes":10,"level":%q,"version":%d}}`, orgID, domain, level, version)))
	}

	pool("critical", 1)
	pool("exceeded", 2)
	pool("exceeded", 3)
	member(alice, "exceeded", 1)
	pool("critical", 4)
	assert.Equal(t, bob, next(), "bob leaves exceeded")
	// The calls run in goroutines: wait for a stray one rather than look once.
	called := func() bool { return len(asked) > 0 }
	assert.Never(t, called, 200*time.Millisecond, 20*time.Millisecond, "alice stays exceeded as a member")
	member(alice, "ok", 2)
	assert.Equal(t, alice, next(), "alice leaves exceeded")
	assert.Never(t, called, 200*time.Millisecond, 20*time.Millisecond, "no call on the other states")
}

func TestQuotaStatesWithoutAContext(t *testing.T) {
	config.UseTestFile(t)
	conf := config.GetConfig()
	previous := conf.Contexts
	t.Cleanup(func() { conf.Contexts = previous })
	exchanges := []config.RabbitExchange{{Name: "quota", Kind: "topic", Queues: []config.RabbitQueue{{Name: QueueQuotaStates}}}}

	conf.Contexts = map[string]interface{}{"off": map[string]interface{}{"quota_states": map[string]interface{}{"enabled": false}}}
	assert.Len(t, new(RabbitMQService).BuildExchangeSpecs(exchanges)[0].Queues, 1, "the queue is consumed, so that it does not grow")
	assert.NoError(t, handleQuotaState(RoutingKeyQuotaPoolChanged, `{`), "a state is acked unread")
}
