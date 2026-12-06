package driveevents_test

import (
	"github.com/cozy/cozy-stack/tests/testutils"
	"os"
	"testing"
)

func TestMain(m *testing.M) { os.Exit(testutils.RunTestMainWithCouchDB(m)) }
