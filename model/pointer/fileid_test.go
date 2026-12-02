package pointer

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAFileIdThatIsNoPointerOfTheDocumentIsLeftAlone(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Docs"}
	t0 := time.Now().UTC().Add(-time.Hour)
	fs := inst.VFS()

	plain, err := vfs.NewFileDoc("report.txt", "io.cozy.files.root-dir", 0, nil, "text/plain", "text", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	f, err := fs.CreateFile(plain, nil)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	other, err := Ensure(inst, b, &Item{ExternalID: "doc-other", Name: "Other.docs-note", AsOf: t0}, nil)
	require.NoError(t, err)

	for _, bad := range []*vfs.FileDoc{plain, other} {
		_, err = Apply(b, &Item{Op: OpRemove, Instance: inst.Domain, ExternalID: "doc-1", FileID: bad.ID(), AsOf: t0.Add(time.Minute)})
		require.NoError(t, err)
		_, err = Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "doc-1", FileID: bad.ID(), Name: "Renamed.docs-note", OnlyIfExists: true, AsOf: t0.Add(time.Minute)})
		require.NoError(t, err)
		kept, err := fs.FileByID(bad.ID())
		require.NoError(t, err, "the file is not destroyed")
		assert.Equal(t, bad.DocName, kept.DocName, "nor renamed")
	}

	own, err := Ensure(inst, b, &Item{ExternalID: "doc-1", Name: "One.docs-note", AsOf: t0}, nil)
	require.NoError(t, err)
	_, err = Apply(b, &Item{Op: OpRemove, Instance: inst.Domain, ExternalID: "doc-1", FileID: own.ID(), AsOf: t0.Add(time.Minute)})
	require.NoError(t, err)
	_, err = fs.FileByID(own.ID())
	assert.Error(t, err, "the pointer of the document is removed")
}
