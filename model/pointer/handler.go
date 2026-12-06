package pointer

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/cozy/cozy-stack/model/driveevents"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/messaging"
	amqp "github.com/rabbitmq/amqp091-go"
	"golang.org/x/net/idna"
	"golang.org/x/sync/errgroup"
)

// Handler applies the batches of pointer commands.
type Handler struct{}

// NewHandler returns the handler of the queue. The commands have no reply.
func NewHandler(_ messaging.Publisher) *Handler {
	return &Handler{}
}

// DefaultWorkers is how many instances of a batch are worked on at once, when
// the queue sets no workers. More workers need as many drive-events workers,
// or the events fall behind the writes: both are set in the config.
const DefaultWorkers = 1

// Handle applies every item of a batch. The items of an instance are applied
// one by one, in the order of the batch; up to workers instances at once. An
// item that can never be applied is logged and counted as handled; any other
// failure asks for the redelivery of the whole batch. An item already applied
// changes nothing again, but for an ensure older than a remove applied
// meanwhile: it makes the pointer again. A failed item does not stop the next
// ones of its instance.
func (h *Handler) Handle(_ context.Context, d amqp.Delivery) error {
	if !config.PointerPreview() {
		return malformed("pointer commands disabled")
	}
	switch d.RoutingKey {
	case RoutingKeyBatch:
	case RoutingKeyDescribe:
		return describe(d.Body)
	default:
		return malformed("unknown routing key %s", d.RoutingKey)
	}
	b, err := ParseBatch(d.Body)
	if err != nil {
		return err
	}
	if !driveevents.IsPointerMime(b.Mime) {
		return malformed("mime %s is not enabled", b.Mime)
	}
	start := time.Now()
	n := workers()
	var g errgroup.Group
	g.SetLimit(n)
	groups := byInstance(b.Items, instanceDomain, n)
	for _, items := range groups {
		g.Go(func() (err error) {
			defer func() {
				if rec := recover(); rec != nil {
					err = fmt.Errorf("panic: %v", rec)
					log.WithDomain(items[0].Instance).Errorf("%s\n%s", err, debug.Stack())
				}
			}()
			for _, it := range items {
				if failed := applyAndLog(b, it); failed != nil {
					err = failed
				}
			}
			return err
		})
	}
	err = g.Wait()
	log.Debugf("batch of %d items on %d instances applied in %s", len(b.Items), len(groups), time.Since(start))
	if err != nil {
		return fmt.Errorf("%s: %w", RoutingKeyBatch, err)
	}
	return nil
}

// applyAndLog applies an item and returns its error only if a redelivery may
// fix it.
func applyAndLog(b *Batch, it *Item) error {
	outcome, err := Apply(b, it)
	switch {
	case err == nil:
		log.WithDomain(it.Instance).Debugf("%s %s: %s", it.Op, it.ExternalID, outcome)
	case errors.Is(err, errDefinitive):
		log.WithDomain(it.Instance).Warnf("%s %s dropped: %s", it.Op, it.ExternalID, err)
	default:
		log.WithDomain(it.Instance).Errorf("%s %s failed: %s", it.Op, it.ExternalID, err)
		return err
	}
	return nil
}

// byInstance splits the items by instance, in the order of the batch, with
// domainOf naming the instance of an item, called up to workers at once. Two
// items on an instance may touch one file under two externalIds, or the same
// pointer with the same asOf, or race on a name in a folder: only their order
// tells which one wins. A batch never reaches an instance by two paths (an
// item redirected to the owner of a drive is applied in the group of the
// instance it names, alongside the group of the owner), which would undo that
// order.
func byInstance(items []Item, domainOf func(string) string, workers int) [][]*Item {
	keys := map[string]string{}
	seen := map[string]bool{}
	var mu sync.Mutex
	var resolve errgroup.Group
	resolve.SetLimit(workers)
	for i := range items {
		domain := items[i].Instance
		if seen[domain] {
			continue
		}
		seen[domain] = true
		resolve.Go(func() error {
			key := domainOf(domain)
			mu.Lock()
			keys[domain] = key
			mu.Unlock()
			return nil
		})
	}
	_ = resolve.Wait()

	var groups [][]*Item
	index := map[string]int{}
	for i := range items {
		key := keys[items[i].Instance]
		n, ok := index[key]
		if !ok {
			n = len(groups)
			index[key] = n
			groups = append(groups, nil)
		}
		groups[n] = append(groups[n], &items[i])
	}
	return groups
}

// instanceDomain is the domain of the instance GetInstance finds for an item,
// aliases included, or the normalized domain when there is none.
func instanceDomain(domain string) string {
	if inst, err := lifecycle.GetInstance(domain); err == nil {
		return inst.Domain
	}
	return normalizedDomain(domain)
}

// normalizedDomain is the domain the way validateDomain reads it.
func normalizedDomain(domain string) string {
	if u, err := idna.ToUnicode(domain); err == nil {
		domain = u
	}
	return strings.ToLower(strings.TrimSpace(domain))
}

// workers is the setting of the queue, or DefaultWorkers.
func workers() int {
	for _, ex := range config.GetConfig().RabbitMQ.Exchanges {
		for _, q := range ex.Queues {
			if q.Name == Queue && q.Workers > 0 {
				return q.Workers
			}
		}
	}
	return DefaultWorkers
}
