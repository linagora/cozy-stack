package pointer

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTheCommandsOfAnInstanceShareOneLock(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Docs"}

	mu := config.Lock().ReadWrite(inst, "pointers")
	require.NoError(t, mu.Lock())
	done := make(chan error, 1)
	go func() {
		_, err := Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "X", Name: "X.docs-note", AsOf: time.Now()})
		done <- err
	}()
	select {
	case <-done:
		t.Fatal("a command of the instance ran while the lock of its pointers was held")
	case <-time.After(300 * time.Millisecond):
	}
	mu.Unlock()
	select {
	case err := <-done:
		assert.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("the command did not run once the lock was released")
	}
}
