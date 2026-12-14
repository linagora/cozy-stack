package sharing

import (
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

func TestSharecodeFromAShortcutTooLarge(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()

	s := &Sharing{SID: "sharecode-too-large"}
	body := []byte("https://alice.example.net/preview?sharecode=abc&pad=" + strings.Repeat("a", 64*1024))
	doc, err := vfs.NewFileDoc("big.url", consts.RootDirID, int64(len(body)), nil,
		consts.ShortcutMimeType, "shortcut", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	doc.AddReferencedBy(s.DocReference())
	f, err := inst.VFS().CreateFile(doc, nil)
	require.NoError(t, err)
	_, err = f.Write(body)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	_, err = s.GetSharecodeFromShortcut(inst)
	require.ErrorIs(t, err, ErrInvalidSharing)
}
