package settings_test

import (
	"testing"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/permission"
	csettings "github.com/cozy/cozy-stack/model/settings"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/gavv/httpexpect/v2"
	"github.com/stretchr/testify/require"
)

func TestPersonalUsage(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	conf := config.GetConfig()
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	testInstance := setup.GetTestInstance(&lifecycle.Options{
		Locale:      "en",
		Timezone:    "Europe/Berlin",
		Email:       "alice@example.com",
		ContextName: "test-context",
	})
	_, token := setup.GetTestClient(consts.Settings)

	svc := csettings.NewServiceMock(t)
	ts := setupRouter(t, testInstance, svc)
	e := testutils.CreateTestClient(t, ts.URL)

	attributes := func() *httpexpect.Object {
		data := e.GET("/settings/personal-usage").
			WithHeader("Authorization", "Bearer "+token).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Value("data").Object()
		data.HasValue("type", "io.cozy.settings")
		data.HasValue("id", "io.cozy.settings.personal-usage")
		return data.Value("attributes").Object()
	}

	conf.Contexts["test-context"] = map[string]interface{}{"quota_states": map[string]interface{}{"enabled": true}}
	t.Cleanup(func() {
		delete(conf.Contexts, "test-context")
		testInstance.QuotaStates = instance.QuotaStates{}
	})

	t.Run("NoState", func(t *testing.T) {
		e.GET("/settings/personal-usage").
			WithHeader("Authorization", "Bearer "+token).
			Expect().Status(404)
	})

	t.Run("NoUsageYet", func(t *testing.T) {
		testInstance.QuotaStates = instance.QuotaStates{
			Pool:   &instance.QuotaState{Level: "ok", Limit: 1000},
			Member: &instance.QuotaState{Level: "ok", Limit: 100},
		}
		e.GET("/settings/personal-usage").
			WithHeader("Authorization", "Bearer "+token).
			Expect().Status(404)
	})

	t.Run("WithLimit", func(t *testing.T) {
		require.NoError(t, testInstance.SetPersonalUsage(42, 1))
		attrs := attributes()
		attrs.HasValue("quota", "100")
		attrs.HasValue("used", "42")
	})

	t.Run("WithoutPersonalLimit", func(t *testing.T) {
		testInstance.QuotaStates.Member = &instance.QuotaState{Level: "ok"}
		attrs := attributes()
		attrs.NotContainsKey("quota")
		attrs.HasValue("used", "42")
	})

	t.Run("NoMemberState", func(t *testing.T) {
		// Like the organization instance: the pool is followed, but no member.
		testInstance.QuotaStates.Member = nil
		e.GET("/settings/personal-usage").
			WithHeader("Authorization", "Bearer "+token).
			Expect().Status(404)
	})

	t.Run("ShareVisitor", func(t *testing.T) {
		// The visitor of a folder shared by link with write access gets the
		// disk usage of the instance, not the member's figures.
		link, err := testInstance.CreateShareCode("personal-usage", "")
		require.NoError(t, err)
		rules := permission.Set{{Type: consts.Files, Verbs: permission.Verbs(permission.POST), Values: []string{"some-dir"}}}
		_, err = permission.CreateShareSet(testInstance, nil, "", map[string]string{"personal-usage": link}, nil,
			permission.Permission{Permissions: rules}, nil, true)
		require.NoError(t, err)
		e.GET("/settings/personal-usage").
			WithHeader("Authorization", "Bearer "+link).
			Expect().Status(403)
	})
}
