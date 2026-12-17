package files

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/cozy/cozy-stack/worker/thumbnail"
	"github.com/stretchr/testify/require"
)

// The clients ask again for a missing thumbnail while its job waits or runs:
// one job is enough for a content and a format.
func TestPushThumbnailJobOncePerFormat(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	fs := inst.VFS()
	doc, err := vfs.NewFileDoc("thumbnail-job.txt", consts.RootDirID, -1, nil, "text/plain", "text", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	f, err := fs.CreateFile(doc, nil)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	pushThumbnailJob(inst, doc, "medium")
	pushThumbnailJob(inst, doc, "medium")
	pushThumbnailJob(inst, doc, "small")
	pushThumbnailJob(inst, doc, "unknown")

	jobs, err := job.GetAllJobs(inst)
	require.NoError(t, err)
	var formats []string
	for _, j := range jobs {
		var msg thumbnail.ImageMessage
		if j.WorkerType != "thumbnail" || j.Message.Unmarshal(&msg) != nil ||
			msg.File == nil || msg.File.ID() != doc.ID() {
			continue
		}
		formats = append(formats, msg.Format)
	}
	require.ElementsMatch(t, []string{"medium", "small"}, formats)
}
