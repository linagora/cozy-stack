package intents

import (
	"net/url"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/app"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/intent"
	"github.com/cozy/cozy-stack/model/oauth"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/cozy/cozy-stack/web/errors"
	"github.com/gavv/httpexpect/v2"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

func TestIntentChannels(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	const (
		contextName         = "intent-channels-test"
		linkedAppSlug       = "mail"
		linkedAppSoftwareID = "registry://mail/stable"
	)
	conf := config.GetConfig()
	if conf.Authentication == nil {
		conf.Authentication = map[string]interface{}{}
	}
	conf.Authentication[contextName] = map[string]interface{}{
		"oidc": map[string]interface{}{
			"allow_app_token_exchange": true,
			"app_token_exchange": map[string]interface{}{
				"mail-web": map[string]interface{}{
					"software_id": linkedAppSoftwareID,
				},
			},
		},
	}
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	ins := setup.GetTestInstance(&lifecycle.Options{
		Domain:      "channels.example.net",
		ContextName: contextName,
	})
	_, _ = setup.GetTestClient(consts.Settings)

	createApp := func(slug string, fields map[string]interface{}) {
		doc := map[string]interface{}{"_id": consts.Apps + "/" + slug, "slug": slug}
		for k, v := range fields {
			doc[k] = v
		}
		require.NoError(t, couchdb.CreateNamedDoc(ins, &couchdb.JSONDoc{Type: consts.Apps, M: doc}))
		_, err := permission.CreateWebappSet(ins, slug, permission.Set{}, "1.0.0")
		require.NoError(t, err)
	}
	createApp("mail", nil)
	// Serves PICK io.cozy.files in V1 only
	createApp("oldfiles", map[string]interface{}{
		"intents": []app.Intent{
			{Action: "PICK", Types: []string{"io.cozy.files"}, Href: "/pick"},
			{Action: "UPLOAD", Types: []string{"image/*"}, Href: "/upload"},
		},
	})
	// Serves its intents through an intents host
	createApp("drive", map[string]interface{}{
		"intents": []app.Intent{
			{Action: "PICK", Types: []string{"io.cozy.files"}, Href: "/intents"},
			{Action: "LOOKUP", Types: []string{"io.cozy.files", "io.cozy.mails.attachments"}, Href: "/intents"},
		},
		"intents_host": "/intents/host",
	})
	mailToken := ins.BuildAppToken("mail", "")

	ts := setup.GetTestServer("/intents", Routes)
	ts.Config.Handler.(*echo.Echo).HTTPErrorHandler = errors.ErrorHandler
	t.Cleanup(ts.Close)

	postChannel := func(e *httpexpect.Expect, token, action, typ string) *httpexpect.Response {
		return e.POST("/intents/channels").
			WithHeader("Authorization", "Bearer "+token).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithHeader("Accept", "application/vnd.api+json").
			WithJSON(map[string]interface{}{
				"data": map[string]interface{}{
					"type":       consts.Intents,
					"attributes": map[string]string{"action": action, "type": typ},
				},
			}).
			Expect()
	}

	var channelID string

	t.Run("OpenChannel", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)
		data := postChannel(e, mailToken, "pick", "io.cozy.files").
			Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Value("data").Object()
		data.HasValue("type", consts.Intents)
		channelID = data.Value("id").String().NotEmpty().Raw()

		attrs := data.Value("attributes").Object()
		attrs.HasValue("client", "https://mail.channels.example.net")
		attrs.HasValue("clientSlug", "mail")
		attrs.Value("frameAncestors").Array().ContainsOnly("https://mail.channels.example.net")
		// The app with an intents host wins over the V1 one
		service := attrs.Value("service").Object()
		service.HasValue("slug", "drive")
		href, err := url.Parse(service.Value("href").String().Raw())
		require.NoError(t, err)
		require.Equal(t, "drive.channels.example.net", href.Host)
		require.Equal(t, "/intents/host", href.Path)
		require.Equal(t, channelID, href.Query().Get("channel"))
		require.Empty(t, href.Query().Get("session_code"))
		// Every action and type the service declares
		attrs.Value("intents").Array().IsEqual([]map[string]string{
			{"action": "PICK", "type": "io.cozy.files"},
			{"action": "LOOKUP", "type": "io.cozy.files"},
			{"action": "LOOKUP", "type": "io.cozy.mails.attachments"},
		})

		doc := &intent.Channel{}
		require.NoError(t, couchdb.GetDoc(ins, consts.Intents, channelID, doc))
		require.True(t, doc.IsChannel())
		require.Equal(t, "io.cozy.apps/mail", doc.Client)
	})

	t.Run("ChannelIsNotAV1Intent", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)
		e.GET("/intents/"+channelID).
			WithHeader("Authorization", "Bearer "+ins.BuildAppToken("drive", "")).
			Expect().Status(403)
	})

	t.Run("NoIntentsHost", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)
		obj := postChannel(e, mailToken, "UPLOAD", "image/png").
			Status(404).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()
		obj.Value("errors").Array().Value(0).Object().HasValue("code", "no_intents_host")
	})

	t.Run("MissingType", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)
		postChannel(e, mailToken, "PICK", "").Status(422)
	})

	t.Run("NoToken", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)
		e.POST("/intents/channels").
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(`{"data":{"attributes":{"action":"PICK","type":"io.cozy.files"}}}`)).
			Expect().Status(403)
	})

	t.Run("TokenExchangeTokenGetsASessionCode", func(t *testing.T) {
		oauthClient := &oauth.Client{
			ClientName:   "mail-web",
			RedirectURIs: []string{"https://foobar"},
			SoftwareID:   linkedAppSoftwareID,
		}
		require.Nil(t, oauthClient.Create(ins, oauth.SoftwareIDPrevalidated))
		tok, err := ins.MakeJWT(consts.AccessTokenAudience,
			oauthClient.ClientID, oauth.BuildLinkedAppScope(linkedAppSlug), "", time.Now())
		require.NoError(t, err)

		e := testutils.CreateTestClient(t, ts.URL)
		attrs := postChannel(e, tok, "LOOKUP", "io.cozy.files").
			Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Value("data").Object().Value("attributes").Object()
		attrs.HasValue("clientSlug", "mail")
		href, err := url.Parse(attrs.Value("service").Object().Value("href").String().Raw())
		require.NoError(t, err)
		require.NotEmpty(t, href.Query().Get("session_code"))
		require.NotEmpty(t, href.Query().Get("channel"))
	})

	t.Run("GetChannelForHost", func(t *testing.T) {
		ch, clientSlug, ok := GetChannelForHost(ins, "drive", channelID)
		require.True(t, ok)
		require.Equal(t, "mail", clientSlug)
		require.Equal(t, "drive", ch.Service.Slug)

		_, _, ok = GetChannelForHost(ins, "oldfiles", channelID)
		require.False(t, ok, "another app cannot load the channel")
		_, _, ok = GetChannelForHost(ins, "drive", "unknown")
		require.False(t, ok)

		v1 := &intent.Intent{Action: "PICK", Type: "io.cozy.files", Client: "io.cozy.apps/mail",
			Services: []intent.Service{{Slug: "drive", Href: "https://drive.channels.example.net/intents"}}}
		require.NoError(t, v1.Save(ins))
		_, _, ok = GetChannelForHost(ins, "drive", v1.ID())
		require.False(t, ok, "a V1 intent is not a channel")
	})
}
