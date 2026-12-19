package pointer

import (
	"sync"

	"golang.org/x/sync/errgroup"
)

// byInstance groups items in batch order. domainOf supplies the shared key for
// aliases of one instance; it is called up to workers (at least one) at a time.
// The key is for ordering only, not for authorization.
func byInstance(items []BatchItem, domainOf func(string) string, workers int) [][]*BatchItem {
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
	return groups
}
