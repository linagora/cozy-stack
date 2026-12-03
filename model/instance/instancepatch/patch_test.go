package instancepatch_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance/instancepatch"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/safehttp"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

func TestQuotaIncreaseAsksSharingPeerToReupload(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	inst := testutils.NewSetup(t, "patch-quota").GetTestInstance(&lifecycle.Options{DiskQuota: 100})

	requests := make(chan string, 1)
	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Method + " " + r.URL.Path
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(peer.Close)
	previousNetworks := config.GetConfig().SafeHTTPTrustedNetworks
	require.NoError(t, safehttp.SetTrustedPrivateNetworks([]string{"127.0.0.1/32"}))
	t.Cleanup(func() { require.NoError(t, safehttp.SetTrustedPrivateNetworks(previousNetworks)) })

	share := &couchdb.JSONDoc{Type: consts.Sharings, M: map[string]interface{}{
		"_id": "test-share", "active": true,
		"rules":       []map[string]string{{"doctype": consts.Files}},
		"members":     []map[string]string{{"instance": peer.URL}},
		"credentials": []map[string]interface{}{{"access_token": map[string]string{"access_token": "test"}}},
	}}
	require.NoError(t, couchdb.CreateNamedDocWithDB(inst, share))

	require.NoError(t, instancepatch.Apply(inst, &lifecycle.Options{DiskQuota: 200}))
	select {
	case request := <-requests:
		require.Equal(t, "POST /sharings/test-share/reupload", request)
	case <-time.After(5 * time.Second):
		t.Fatal("sharing peer did not receive a reupload request")
	}
}
