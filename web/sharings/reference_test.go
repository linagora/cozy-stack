package sharings_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/contact"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/cozy/cozy-stack/web/sharings"
	"github.com/gavv/httpexpect/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSharingAPIIgnoresReference(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	for _, method := range []string{http.MethodPost, http.MethodPut} {
		t.Run(method, func(t *testing.T) {
			setup := testutils.NewSetup(t, t.Name())
			inst := setup.GetTestInstance()
			ts := setup.GetTestServer("/sharings", sharings.Routes)
			dir, err := vfs.Mkdir(inst.VFS(), "/Drive", nil)
			require.NoError(t, err)
			token := generateAppToken(inst, "drive", consts.Files)
			path := "/sharings/"
			if method == http.MethodPut {
				path += "incoming-drive"
			}
			obj := httpexpect.Default(t, ts.URL).Request(method, path).
				WithHeader("Authorization", "Bearer "+token).
				WithHeader("Content-Type", "application/vnd.api+json").
				WithJSON(map[string]any{"data": map[string]any{
					"id": "incoming-drive", "type": consts.Sharings,
					"attributes": map[string]any{
						"drive":     true,
						"reference": sharing.Reference{Source: "app", ID: "object", Revision: 1},
						"rules":     []sharing.Rule{{Title: "Drive", DocType: consts.Files, Values: []string{dir.ID()}}},
					},
				}}).
				Expect().Status(http.StatusCreated).
				JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).Object()
			id := obj.Path("$.data.id").String().Raw()
			stored, err := sharing.FindSharing(inst, id)
			require.NoError(t, err)
			assert.Nil(t, stored.Reference)
		})
	}
}

func TestAutoAcceptOfTrustedContacts(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	cfg := config.GetConfig()
	prevContexts := cfg.Contexts
	cfg.Contexts = map[string]interface{}{
		config.DefaultInstanceContext: map[string]interface{}{
			"sharing": map[string]interface{}{"auto_accept_trusted": true, "auto_accept_trusted_contacts": true},
		},
	}
	t.Cleanup(func() { cfg.Contexts = prevContexts })
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	ts := setup.GetTestServer("/sharings", sharings.Routes)
	// The queued job answers to this server, not to the network.
	bob := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(bob.Close)
	c := contact.New()
	c.M["email"] = []interface{}{map[string]interface{}{"address": "bob@example.org"}}
	require.NoError(t, couchdb.CreateDoc(inst, c))
	require.NoError(t, c.MarkAsTrusted(inst, bob.URL))

	put := func(id, instanceURL string) {
		httpexpect.Default(t, ts.URL).PUT("/sharings/"+id).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithJSON(map[string]any{"data": map[string]any{
				"id": id, "type": consts.Sharings,
				"attributes": map[string]any{
					"drive":       true,
					"rules":       []sharing.Rule{{Title: "Drive", DocType: consts.Files, Values: []string{"dir"}}},
					"members":     []sharing.Member{{Status: sharing.MemberStatusOwner, Email: "bob@example.org", Instance: instanceURL}},
					"credentials": []sharing.Credentials{{State: "state"}},
				},
			}}).
			Expect().Status(http.StatusCreated)
	}
	put("known", bob.URL)
	require.Eventually(t, func() bool { return hasAutoAcceptJobForSharing(inst, "known") }, 5*time.Second, 25*time.Millisecond)
	put("spoofed", "https://evil.example.org")
	assertNoAutoAcceptJobForSharing(t, inst, "spoofed")
}
