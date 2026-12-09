package session_test

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/session"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

func TestStoreNewLoginEntryInBackground(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()

	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) Firefox/133.0")
	session.StoreNewLoginEntryInBackground(inst, "the-session", "", req, "session_code")

	require.Eventually(t, func() bool {
		var entries []*session.LoginEntry
		err := couchdb.GetAllDocs(inst, consts.SessionsLogins, &couchdb.AllDocsRequest{}, &entries)
		if err != nil {
			return false
		}
		for _, entry := range entries {
			if entry.SessionID == "the-session" {
				return entry.UA == req.UserAgent() && entry.IP != ""
			}
		}
		return false
	}, 10*time.Second, 50*time.Millisecond)
}
