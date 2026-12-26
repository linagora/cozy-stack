package sharings

import (
	"errors"
	"testing"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
)

// FailDriveMemberLookup makes the lookup of the member who acts in a drive of
// another instance fail, for the time of the test.
func FailDriveMemberLookup(t *testing.T) {
	previous := findDriveMember
	findDriveMember = func(*instance.Instance, *sharing.Sharing) (*sharing.Member, error) {
		return nil, errors.New("lookup failed")
	}
	t.Cleanup(func() { findDriveMember = previous })
}
