package pointer

import (
	"testing"
	"time"
)

func TestCheckPersonalPointerCreation(t *testing.T) {
	mark := time.Date(2026, 12, 18, 12, 0, 0, 50, time.UTC)
	before := mark.Add(-time.Nanosecond)
	after := mark.Add(time.Nanosecond)
	sameInstant := mark.In(time.FixedZone("UTC-05", -5*60*60))

	for _, tc := range []struct {
		name         string
		asOf         time.Time
		mark         time.Time
		onlyIfExists bool
		want         personalCreationDecision
	}{
		{"before a known mark", before, mark, false, personalCreationStale},
		{"at the mark in a different zone", sameInstant, mark, false, personalCreationUndetermined},
		{"after the mark", after, mark, false, personalCreationUndetermined},
		{"no applicable mark known", before, time.Time{}, false, personalCreationUndetermined},
		{"existing only without a mark", before, time.Time{}, true, personalCreationExistingOnly},
		{"existing only after the mark", after, mark, true, personalCreationExistingOnly},
		{"staleness takes precedence", before, mark, true, personalCreationStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := checkPersonalPointerCreation(tc.asOf, tc.mark, tc.onlyIfExists); got != tc.want {
				t.Errorf("creation decision = %v, want %v", got, tc.want)
			}
		})
	}
}
