package pointer

import (
	"fmt"
	"runtime/debug"
	"sync"

	"golang.org/x/sync/errgroup"
)

// byInstance groups items in batch order. domainOf supplies the shared key for
// aliases of one instance; it is called up to workers (at least one) at a time.
// The key is for ordering only, not for authorization. If a resolver panics,
// no grouping is returned: the failed lookup might share another item's key.
func byInstance(items []BatchItem, domainOf func(string) string, workers int) ([][]*BatchItem, error) {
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
		resolve.Go(func() (err error) {
			defer func() {
				if rec := recover(); rec != nil {
					err = fmt.Errorf("instance resolver panic: %v", rec)
					log.WithDomain(domain).Errorf("%s\n%s", err, debug.Stack())
				}
			}()
			key := domainOf(domain)
			mu.Lock()
			keys[domain] = key
			mu.Unlock()
			return nil
		})
	}
	if err := resolve.Wait(); err != nil {
		return nil, err
	}

	var groups [][]*BatchItem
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
	return groups, nil
}
