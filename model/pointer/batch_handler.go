package pointer

import "errors"

// errDefinitive marks an item that a redelivery cannot fix.
var errDefinitive = errors.New("definitive")

// handleBatch processes a batch body after the caller has established the
// sender's authority. apply follows dispatchBatch's concurrency contract,
// checks authority for its target before writing, marks permanent item errors
// with errDefinitive (not rabbitmq.ErrMalformed), and logs those refusals itself.
func handleBatch(body []byte, domainOf func(string) string, workers int, apply func(*Batch, *BatchItem) error) error {
	b, err := ParseBatch(body)
	if err != nil {
		return err
	}
	return dispatchBatch(b, domainOf, workers, func(b *Batch, it *BatchItem) error {
		if err := it.check(b); err != nil {
			log.Warn("Skipped invalid pointer batch item")
			return nil
		}
		err := apply(b, it)
		if errors.Is(err, errDefinitive) {
			return nil
		}
		return err
	})
}
