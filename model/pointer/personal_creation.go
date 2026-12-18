package pointer

import "time"

type personalCreationDecision uint8

const (
	personalCreationUndetermined personalCreationDecision = iota
	personalCreationStale
	personalCreationExistingOnly
)

// checkPersonalPointerCreation can rule out creation for a validated ensure
// whose destination has already been resolved as personal. A nonzero mark
// must already be known to apply to this command. No result authorizes a write.
func checkPersonalPointerCreation(asOf, applicableSyncMark time.Time, onlyIfExists bool) personalCreationDecision {
	switch {
	case !applicableSyncMark.IsZero() && asOf.Before(applicableSyncMark):
		return personalCreationStale
	case onlyIfExists:
		return personalCreationExistingOnly
	default:
		return personalCreationUndetermined
	}
}
