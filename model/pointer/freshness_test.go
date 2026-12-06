package pointer

import (
	"github.com/cozy/cozy-stack/model/vfs"
	"testing"
)

func TestReconciliationRespectsUserSuffixes(t *testing.T) {
	for _, c := range []struct {
		name string
		same bool
	}{{"A (2).doc", true}, {"A (100).doc", false}, {"A (2).pdf", false}} {
		if unchanged(&vfs.FileDoc{DocName: c.name}, Wanted{Name: "A.doc"}) != c.same {
			t.Error(c.name)
		}
	}
}
