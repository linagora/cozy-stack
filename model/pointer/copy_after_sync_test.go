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

// Review repro 2: a sync of the person between a copy made in Drive and the
// handling of file.copied must not make the take-in of the copy stale.
func TestReviewCopyTakenInAfterASync(t *testing.T) {
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Docs"}
	t0 := time.Now().UTC().Add(-time.Hour)
	_, err := Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "src", Name: "Plan.docs-note", Role: "owner", AsOf: t0})
	require.NoError(t, err)
	source, err := FindByExternalID(inst, "src")
	require.NoError(t, err)
	copied, err := vfs.CreateFileDocCopy(source, "", "Plan (copy).docs-note")
	require.NoError(t, err)
	require.NoError(t, inst.VFS().CopyFile(source, copied))
	copyTime := time.Now().UTC()
	time.Sleep(20 * time.Millisecond)
	// A sync of the person, read after the copy, applied before file.copied
	_, err = Apply(b, &Item{Op: OpSync, Instance: inst.Domain, Scope: ScopePersonal, AsOf: time.Now().UTC(),
		Wanted: []Wanted{{ExternalID: "src", Name: "Plan.docs-note", Role: "owner"}}})
	require.NoError(t, err)
	// file.copied: the service takes the copy in, dated by the gesture
	out, err := Apply(b, &Item{Op: OpEnsure, Instance: inst.Domain, ExternalID: "copy-doc", FileID: copied.ID(), Name: "Plan (copy).docs-note", Role: "owner", OnlyIfExists: true, AsOf: copyTime})
	require.NoError(t, err)
	assert.Equal(t, Done, out)
	f, err := inst.VFS().FileByID(copied.ID())
	require.NoError(t, err)
	assert.Equal(t, "copy-doc", f.Metadata[ExternalIDKey], "the copy must be taken in")
	assert.NotContains(t, f.Metadata, vfs.MetadataExternalCopyOf)
}
