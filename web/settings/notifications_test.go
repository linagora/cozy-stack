package settings_test

import (
	"maps"
	"testing"

	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/permission"
	csettings "github.com/cozy/cozy-stack/model/settings"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/gavv/httpexpect/v2"
	"github.com/stretchr/testify/require"
)

func TestNotifications(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	testInstance := setup.GetTestInstance(&lifecycle.Options{Email: "alice@example.com"})

	ts := setupRouter(t, testInstance, csettings.NewServiceMock(t))
	e := testutils.CreateTestClient(t, ts.URL)

	const docID = "io.cozy.settings.notifications"
	_, token := setup.GetTestClient("io.cozy.settings:GET,PUT:" + docID)

	// The values are the contract with the clients, not those of the code.
	events := func(changes map[string]interface{}) map[string]interface{} {
		all := map[string]interface{}{
			"drive.item.opened":     true,
			"drive.item.downloaded": true,
			"drive.file.updated":    false,
			"drive.file.created":    false,
			"drive.folder.created":  false,
		}
		maps.Copy(all, changes)
		return all
	}
	mail := func(frequency string, events map[string]interface{}) map[string]interface{} {
		return map[string]interface{}{
			"mail": map[string]interface{}{"frequency": frequency, "events": events},
		}
	}
	get := func(tok string) *httpexpect.Response {
		return e.GET("/settings/notifications").
			WithHeader("Authorization", "Bearer "+tok).
			Expect()
	}
	put := func(tok, rev string, attributes map[string]interface{}) *httpexpect.Response {
		return e.PUT("/settings/notifications").
			WithHeader("Authorization", "Bearer "+tok).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithJSON(map[string]interface{}{"data": map[string]interface{}{
				"type":       "io.cozy.settings",
				"id":         docID,
				"meta":       map[string]interface{}{"rev": rev},
				"attributes": attributes,
			}}).
			Expect()
	}
	expectData := func(res *httpexpect.Response, attributes map[string]interface{}) *httpexpect.Object {
		data := res.Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Value("data").Object()
		data.HasValue("type", "io.cozy.settings")
		data.HasValue("id", docID)
		data.HasValue("attributes", attributes)
		return data
	}
	revOf := func(data *httpexpect.Object) string {
		return data.Value("meta").Object().Value("rev").String().NotEmpty().Raw()
	}

	var firstRev, lastRev string
	lastSaved := mail("daily", events(map[string]interface{}{"drive.file.updated": true}))

	t.Run("Defaults", func(t *testing.T) {
		data := expectData(get(token), mail("instant", events(nil)))
		data.Value("meta").Object().NotContainsKey("rev")
	})

	t.Run("RevisionWithoutDocument", func(t *testing.T) {
		put(token, "1-2d9b7ef014d10549c2b4e206672d3e44", mail("daily", events(nil))).Status(409)
	})

	t.Run("Save", func(t *testing.T) {
		weekly := mail("weekly", events(map[string]interface{}{"drive.item.opened": false}))
		firstRev = revOf(expectData(put(token, "", weekly), weekly))
		expectData(get(token), weekly)

		lastRev = revOf(expectData(put(token, firstRev, lastSaved), lastSaved))
		require.NotEqual(t, firstRev, lastRev)
	})

	t.Run("StaleRevision", func(t *testing.T) {
		put(token, firstRev, mail("instant", events(nil))).Status(409)
		put(token, "", mail("instant", events(nil))).Status(409)
	})

	t.Run("InvalidPreferences", func(t *testing.T) {
		missingEvent := events(nil)
		delete(missingEvent, "drive.folder.created")
		unknownAttribute := mail("instant", events(nil))
		unknownAttribute["push"] = map[string]interface{}{}

		for name, attributes := range map[string]map[string]interface{}{
			"unknown frequency": mail("monthly", events(nil)),
			"missing frequency": {"mail": map[string]interface{}{"events": events(nil)}},
			"unknown event":     mail("instant", events(map[string]interface{}{"drive.file.deleted": true})),
			"missing event":     mail("instant", missingEvent),
			"event null":        mail("instant", events(map[string]interface{}{"drive.file.updated": nil})),
			"event not boolean": mail("instant", events(map[string]interface{}{"drive.file.updated": "yes"})),
			"unknown attribute": unknownAttribute,
			"missing mail":      {},
		} {
			t.Run(name, func(t *testing.T) {
				put(token, lastRev, attributes).Status(422)
			})
		}
	})

	t.Run("WithoutAttributes", func(t *testing.T) {
		e.PUT("/settings/notifications").
			WithHeader("Authorization", "Bearer "+token).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithJSON(map[string]interface{}{"data": map[string]interface{}{
				"type": "io.cozy.settings",
				"id":   docID,
				"meta": map[string]interface{}{"rev": lastRev},
			}}).
			Expect().Status(400)
	})

	t.Run("Permissions", func(t *testing.T) {
		_, readToken := setup.GetTestClient("io.cozy.settings:GET")
		get(readToken).Status(200)
		for _, scope := range []string{
			consts.Files,
			"io.cozy.settings:PUT",
			"io.cozy.settings:GET:io.cozy.settings.instance",
		} {
			_, tok := setup.GetTestClient(scope)
			get(tok).Status(403)
		}
		for _, scope := range []string{
			consts.Files,
			"io.cozy.settings:GET",
			"io.cozy.settings:PUT:io.cozy.settings.instance",
		} {
			_, tok := setup.GetTestClient(scope)
			put(tok, lastRev, mail("instant", events(nil))).Status(403)
		}
	})

	t.Run("SharingTokens", func(t *testing.T) {
		link, err := testInstance.CreateShareCode("notifications", "")
		require.NoError(t, err)
		rules := permission.Set{{Type: consts.Files, Verbs: permission.ALL, Values: []string{"some-dir"}}}
		_, err = permission.CreateShareSet(testInstance, nil, "", map[string]string{"notifications": link}, nil,
			permission.Permission{Permissions: rules}, nil, true)
		require.NoError(t, err)

		member := sharing.Member{Status: sharing.MemberStatusReady, Email: "bob@example.net", Instance: "https://bob.example.net"}
		client, err := sharing.CreateOAuthClient(testInstance, &member)
		require.NoError(t, err)
		t.Cleanup(func() {
			creds := &sharing.Credentials{InboundClientID: client.ClientID}
			require.NoError(t, sharing.DeleteOAuthClient(testInstance, &member, creds))
		})
		access, err := sharing.CreateAccessToken(testInstance, client, "some-sharing", permission.ALL)
		require.NoError(t, err)

		for name, tok := range map[string]string{"link": link, "member": access.AccessToken} {
			t.Run(name, func(t *testing.T) {
				get(tok).Status(403)
				put(tok, lastRev, mail("instant", events(nil))).Status(403)
			})
		}
	})

	t.Run("RefusedSavesChangeNothing", func(t *testing.T) {
		data := expectData(get(token), lastSaved)
		require.Equal(t, lastRev, revOf(data))
	})

	t.Run("InvalidStoredDocument", func(t *testing.T) {
		for name, stored := range map[string]interface{}{
			"mail not an object": "never",
			"event not boolean":  mail("daily", events(map[string]interface{}{"drive.file.updated": "yes"}))["mail"],
			"unknown frequency":  mail("monthly", events(nil))["mail"],
		} {
			t.Run(name, func(t *testing.T) {
				current, err := csettings.GetNotificationPreferences(testInstance)
				require.NoError(t, err)
				doc := &couchdb.JSONDoc{Type: consts.Settings, M: map[string]interface{}{
					"_id": docID, "_rev": current.Rev(), "mail": stored,
				}}
				require.NoError(t, couchdb.UpdateDoc(testInstance, doc))

				data := expectData(get(token), mail("instant", events(nil)))
				require.Equal(t, doc.Rev(), revOf(data))
				expectData(put(token, doc.Rev(), lastSaved), lastSaved)
				expectData(get(token), lastSaved)
			})
		}
	})
}
