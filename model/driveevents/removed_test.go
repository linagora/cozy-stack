package driveevents_test

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/driveevents"
	"github.com/cozy/cozy-stack/model/pointer"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTheRemovalByTheServiceNamesTheService(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	var destroyed []*driveevents.File
	t.Cleanup(driveevents.SetEmit(func(_ prefixer.Prefixer, eventType string, data any) {
		if eventType == driveevents.FileDestroyed {
			destroyed = append(destroyed, data.(*driveevents.File))
		}
	}))

	doc, err := vfs.NewFileDoc("Plan.docs-note", consts.RootDirID, 0, nil, "application/vnd.twake.docs", "", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	doc.Metadata = vfs.Metadata{"externalId": "doc-1"}
	f, err := inst.VFS().CreateFile(doc, nil)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	b := &pointer.Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Docs"}
	_, err = pointer.Apply(b, &pointer.Item{Op: pointer.OpRemove, Instance: inst.Domain, ExternalID: "doc-1", AsOf: time.Now().UTC()})
	require.NoError(t, err)

	require.Len(t, destroyed, 1)
	assert.Equal(t, "docs-side-service", destroyed[0].WrittenBy)
}
