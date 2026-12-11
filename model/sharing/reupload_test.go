package sharing

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cozy/cozy-stack/client/auth"
	build "github.com/cozy/cozy-stack/pkg/config"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAskReuploadSkipsADrive(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()

	// safehttp blocks loopback addresses outside dev mode; enable it so the
	// in-memory httptest server is reachable.
	oldBuildMode := build.BuildMode
	build.BuildMode = build.ModeDev
	t.Cleanup(func() { build.BuildMode = oldBuildMode })

	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)

	newSharing := func(drive bool) *Sharing {
		s := &Sharing{
			Active:      true,
			Drive:       drive,
			Rules:       []Rule{{Title: "files", DocType: consts.Files, Values: []string{"some-dir"}}},
			Members:     []Member{{Status: MemberStatusOwner, Instance: srv.URL}, {Status: MemberStatusReady}},
			Credentials: []Credentials{{AccessToken: &auth.AccessToken{AccessToken: "test-token"}}},
		}
		require.NoError(t, couchdb.CreateDoc(inst, s))
		return s
	}
	synced := newSharing(false)
	newSharing(true)

	require.NoError(t, AskReupload(inst))
	assert.Equal(t, []string{"/sharings/" + synced.SID + "/reupload"}, paths)
}
