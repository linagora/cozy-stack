package pointer

import "errors"

// errDefinitive marks an item that a redelivery cannot fix.
var errDefinitive = errors.New("definitive")

var errOutsidePersonalEnsureScope = errors.New("outside personal ensure scope")

// personalEnsureTarget is established independently of the message by the
// caller: the canonical personal instance and root document, with their
// expected wire app and MIME. A target does not establish sender authority.
type personalEnsureTarget struct {
	instance, document, app, mime string
}

// handlePersonalEnsureBatch processes a batch after the caller has established
// the sender's authority. apply follows dispatchBatch's contract: it must not
// mutate the batch envelope or access other items. It still checks the effective
// target and private folder before writing; Batch.Folder is not authority for
// placement. It marks permanent item errors with errDefinitive and logs them.
func handlePersonalEnsureBatch(body []byte, target personalEnsureTarget, apply func(*Batch, *BatchItem) error) error {
	b, err := ParseBatch(body)
	if err != nil {
		return err
	}
	if target.instance == "" || target.document == "" || b.App != target.app || b.Mime != target.mime {
		return errOutsidePersonalEnsureScope
	}
	for _, it := range b.Items {
		if it.Instance != target.instance || it.DocExternalID != target.document || !isInitialPersonalEnsure(it) {
			return errOutsidePersonalEnsureScope
		}
	}
	// Every item names the same canonical instance; there are no aliases to resolve.
	return dispatchBatch(b, func(host string) string { return host }, 1, func(b *Batch, it *BatchItem) error {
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

// isInitialPersonalEnsure matches the wire form of the first personal ensure.
// This does not decide whether a pointer already exists or should be created.
func isInitialPersonalEnsure(it BatchItem) bool {
	return it.Op == OpEnsure && it.Role == "owner" && it.Trashed != nil && !*it.Trashed &&
		it.Scope == "" && it.FileID == "" && it.DirID == "" && it.MemberHost == "" &&
		it.FallbackDestination == nil && !it.OnlyIfExists && it.Proof == "" && len(it.Wanted) == 0
}
