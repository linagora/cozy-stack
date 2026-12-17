package thumbnail

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

func TestThumbnail(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()

	t.Run("PDFWithTinyIsNotDownloaded", func(t *testing.T) {
		fs := inst.VFS()
		root, err := fs.DirByID(consts.RootDirID)
		require.NoError(t, err)
		content := []byte("not really a PDF")
		// A text file, so that the thumbnail trigger leaves it alone.
		doc, err := vfs.NewFileDoc("tiny-exists.txt", root.DocID, int64(len(content)), nil,
			"text/plain", "text", time.Now(), false, false, false, nil)
		require.NoError(t, err)
		file, err := fs.CreateFile(doc, nil)
		require.NoError(t, err)
		_, err = file.Write(content)
		require.NoError(t, err)
		require.NoError(t, file.Close())
		defer func() { _ = fs.DestroyFile(doc) }()

		th, err := inst.ThumbsFS().CreateThumb(doc, "tiny")
		require.NoError(t, err)
		_, err = th.Write([]byte("tiny"))
		require.NoError(t, err)
		require.NoError(t, th.Commit())

		// The content of this PDF cannot be opened: the tiny thumbnail must
		// be checked before the file is downloaded, as nothing would close it.
		pdf := doc.Clone().(*vfs.FileDoc)
		pdf.DocName = "missing.pdf"
		pdf.Class = "pdf"
		pdf.Mime = "application/pdf"
		j := &job.Job{Domain: inst.Domain, WorkerType: "thumbnail"}
		ctx, cancel := job.NewTaskContext("test", j, inst)
		defer cancel()
		require.NoError(t, generateThumbnails(ctx, pdf))
	})
}
