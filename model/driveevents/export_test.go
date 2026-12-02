package driveevents

import "github.com/cozy/cozy-stack/pkg/prefixer"

// SetEmit replaces the publication of the events, and returns what restores it.
func SetEmit(f func(prefixer.Prefixer, string, any)) func() {
	emit = f
	return func() { emit = Emit }
}
