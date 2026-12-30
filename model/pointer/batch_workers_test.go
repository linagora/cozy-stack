package pointer

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/tests/testutils"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/require"
)

// The pointer workers apply the instances of a batch at once: an
// instance whose pointers are locked does not hold the next one.
func TestABatchAppliesItsInstancesAtOnce(t *testing.T) {
	first := pointerInstance(t)
	second := testutils.NewSetup(t, t.Name()+"second").GetTestInstance()
	installPointerApp(t, second, "docsng", docsMime)
	mu := config.Lock().LongOperation(first, "pointers")
	require.NoError(t, mu.Lock())
	locked := true
	defer func() {
		if locked {
			mu.Unlock()
		}
	}()

	h := commandHandler{senders: testHandler.senders, workers: 2}
	at := time.Now().UTC()
	done := make(chan error, 1)
	go func() {
		done <- h.Handle(context.Background(), amqp.Delivery{RoutingKey: RoutingKeyBatch, UserId: testSender,
			Body: batchOf(ensureAt(first, "doc", "First.docs-note", at), ensureAt(second, "doc", "Second.docs-note", at))})
	}()
	require.Eventually(t, func() bool { return len(pointersOf(t, second, "doc")) == 1 }, 10*time.Second, 50*time.Millisecond,
		"the second instance is applied while the first one waits")
	require.Empty(t, pointersOf(t, first, "doc"))

	mu.Unlock()
	locked = false
	require.NoError(t, <-done)
	require.Len(t, pointersOf(t, first, "doc"), 1)
}

// The configuration sets the workers, 1 when it sets none.
func TestTheConfigurationSetsTheWorkers(t *testing.T) {
	conf := &config.Config{PointerCommands: true}
	require.Equal(t, 1, commandHandlerOf(conf, nil).(commandHandler).workers)

	conf.PointerWorkers = 8
	require.Equal(t, 8, commandHandlerOf(conf, nil).(commandHandler).workers)
}

// An alias that cannot be resolved for now, between two commands on the same
// pointer under the canonical domain: the items stay in the order of the batch,
// which alone tells apart two commands read at the same time.
func TestAnUnresolvedAliasKeepsTheOrderOfItsInstance(t *testing.T) {
	const alias = "alias.example"
	inst := pointerInstance(t)
	at := time.Now().UTC()
	aliased := *inst
	aliased.Domain = alias
	body := batchOf(
		ensureAt(inst, "doc", "First.docs-note", at),
		ensureAt(&aliased, "doc", "Second.docs-note", at),
		ensureAt(inst, "doc", "Third.docs-note", at),
	)
	get := func(domain string) (*instance.Instance, error) {
		if domain == alias {
			return inst, nil
		}
		return lifecycle.GetInstance(domain)
	}
	run := &batchRun{apps: map[string]string{}}
	var applied []string
	err := handleBatch(body, testSenderConfig, func(domain string) (string, error) {
		if domain == alias {
			return "", errors.New("couchdb is down")
		}
		return instanceKeyFrom(domain, get)
	}, 4, func(b *Batch, it *BatchItem) error {
		// The first command is slow: another group would overtake it.
		if it.Name == "First.docs-note" {
			time.Sleep(200 * time.Millisecond)
		}
		applied = append(applied, it.Name)
		if it.Instance == alias {
			it.Instance = inst.Domain
		}
		return run.applyCommand(b, it)
	})
	require.NoError(t, err)
	require.Equal(t, []string{"First.docs-note", "Second.docs-note", "Third.docs-note"}, applied)
	files := pointersOf(t, inst, "doc")
	require.Len(t, files, 1)
	require.Equal(t, "Third.docs-note", files[0].DocName)
}
