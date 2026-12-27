package pointer

import (
	"fmt"
	"runtime/debug"

	"golang.org/x/sync/errgroup"
)

// dispatchBatch runs the commands of a parsed batch in order within each
// instance. The caller must establish authority separately before dispatch.
// apply checks each item, handles definitive rejections itself and returns only
// failures for redelivery. It may read the batch envelope and edit its own
// item, but must not access the other items or modify the batch.
func dispatchBatch(b *Batch, domainOf func(string) (string, error), workers int, apply func(*Batch, *BatchItem) error) error {
	workers = max(1, workers)
	groups, err := byInstance(b.Items, domainOf, workers)
	if err != nil {
		return fmt.Errorf("%s: %w", RoutingKeyBatch, err)
	}
	var g errgroup.Group
	g.SetLimit(workers)
	for _, items := range groups {
		g.Go(func() (err error) {
			defer func() {
				if rec := recover(); rec != nil {
					err = fmt.Errorf("panic: %v", rec)
					log.WithDomain(items[0].Instance).Errorf("%s\n%s", err, debug.Stack())
				}
			}()
			for _, it := range items {
				if failed := apply(b, it); failed != nil {
					err = failed
				}
			}
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return fmt.Errorf("%s: %w", RoutingKeyBatch, err)
	}
	return nil
}
