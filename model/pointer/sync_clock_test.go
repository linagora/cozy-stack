package pointer

import (
	"github.com/cozy/cozy-stack/tests/testutils"
	"testing"
	"time"
)

func TestPersistedClockNeverMovesBackward(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	now := time.Now().UTC()
	for _, at := range []time.Time{now, now.Add(-time.Hour)} {
		if err := writeSyncMark(inst, "application/example", at); err != nil {
			t.Fatal(err)
		}
	}
	got, err := readSyncMark(inst, "application/example")
	if err != nil || !got.Equal(now) {
		t.Fatal(got, err)
	}
}
