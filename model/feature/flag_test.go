package feature

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/gofrs/uuid/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func uuidv7() string {
	return uuid.Must(uuid.NewV7()).String()
}

func TestFeatureFlagRatio(t *testing.T) {
	inst := instance.Instance{
		DocID:       uuidv7(),
		ContextName: "testing",
	}
	var data []interface{}
	err := json.Unmarshal([]byte(`[
	{"ratio": 0.1, "value": 1},
	{"ratio": 0.2, "value": 2},
	{"ratio": 0.4, "value": 4}
]`), &data)
	assert.NoError(t, err)

	results := make(map[interface{}]int)
	for i := 0; i < 10000; i++ {
		key := fmt.Sprintf("%d-feature", i)
		value := applyRatio(&inst, key, data)
		results[value]++
	}
	assert.InDelta(t, 1000, results[float64(1)], 100)
	assert.InDelta(t, 2000, results[float64(2)], 100)
	assert.InDelta(t, 4000, results[float64(4)], 100)
	assert.InDelta(t, 3000, results[nil], 100)
}

func TestFeatureFlagList(t *testing.T) {
	var flags Flags
	err := json.Unmarshal(
		[]byte(`{
		  "flag1": { "list": ["other", "val"] },
		  "flag2": { "list": ["other"] },
		  "flag3": { "list": [] },
		  "flag4": ["val"],
		  "flag5": "val"
		}`),
		&flags,
	)
	require.NoError(t, err)

	// GetList
	list, err := flags.GetList("flag1")
	require.NoError(t, err)
	assert.EqualValues(t, []interface{}{"other", "val"}, list)
	_, err = flags.GetList("flag4")
	assert.Error(t, err)
	_, err = flags.GetList("flag5")
	assert.Error(t, err)

	// HasListItem
	hasVal, err := flags.HasListItem("flag1", "val")
	require.NoError(t, err)
	assert.True(t, hasVal)
	hasVal, _ = flags.HasListItem("flag2", "val")
	assert.False(t, hasVal)
	hasVal, _ = flags.HasListItem("flag3", "val")
	assert.False(t, hasVal)
	_, err = flags.HasListItem("flag4", "val")
	assert.Error(t, err)
	_, err = flags.HasListItem("flag5", "val")
	assert.Error(t, err)
}

func TestGetFlagsOrgIDPlaceholder(t *testing.T) {
	config.UseTestFile(t)

	const name = "app.embedded-app-url"
	const template = "https://app-{orgId}.example.com"
	getFlags := func(t *testing.T, orgID string, value interface{}) *Flags {
		t.Helper()
		inst := &instance.Instance{
			DocID:        uuidv7(),
			Domain:       "alice.example.com",
			OrgID:        orgID,
			FeatureFlags: map[string]interface{}{name: value},
		}
		flags, err := GetFlags(inst)
		require.NoError(t, err)
		return flags
	}

	t.Run("is replaced by the organization of the instance", func(t *testing.T) {
		flags := getFlags(t, "acme12ab34", template)
		assert.Equal(t, "https://app-acme12ab34.example.com", flags.M[name])
	})

	t.Run("leaves the source as it was written", func(t *testing.T) {
		flags := getFlags(t, "acme12ab34", template)
		require.NotEmpty(t, flags.Sources)
		assert.Equal(t, template, flags.Sources[0].M[name])
	})

	for label, orgID := range map[string]string{
		"has no organization":    "",
		"has a dot in its id":    "acme.evil",
		"has a slash in its id":  "acme/evil",
		"has an at in its id":    "acme@evil",
		"has a space in its id":  "acme evil",
		"has a quote in its id":  "acme'",
		"has a hyphen at an end": "acme-",
	} {
		t.Run("drops the flag when the instance "+label, func(t *testing.T) {
			flags := getFlags(t, orgID, template)
			assert.NotContains(t, flags.M, name)
		})
	}

	for _, value := range []interface{}{"https://app.example.com", "", true, 42.0} {
		t.Run(fmt.Sprintf("leaves %v alone", value), func(t *testing.T) {
			assert.Equal(t, value, getFlags(t, "acme12ab34", value).M[name])
			assert.Equal(t, value, getFlags(t, "", value).M[name])
		})
	}
}

func TestGlobalFlagsAreCached(t *testing.T) {
	if testing.Short() {
		t.Skip("CouchDB is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	if _, err := couchdb.CheckStatus(context.Background()); err != nil {
		t.Fatal("This test need couchdb to run.")
	}

	const name = "test.cached-flag"
	inst := &instance.Instance{DocID: uuidv7(), ContextName: "flags-" + uuidv7()}
	id := ContextFlagsID(inst.ContextName)
	t.Cleanup(func() { RefreshGlobalFlagsCache(id) })

	flags, err := GetFlags(inst)
	require.NoError(t, err)
	assert.NotContains(t, flags.M, name, "no context document yet")

	doc := &couchdb.JSONDoc{Type: consts.Settings, M: map[string]interface{}{
		"_id": id,
		name:  []interface{}{map[string]interface{}{"ratio": 1.0, "value": true}},
	}}
	require.NoError(t, couchdb.CreateNamedDocWithDB(prefixer.GlobalPrefixer, doc))
	t.Cleanup(func() { _ = couchdb.DeleteDoc(prefixer.GlobalPrefixer, doc) })

	flags, err = GetFlags(inst)
	require.NoError(t, err)
	assert.NotContains(t, flags.M, name, "the missing document is cached")

	enabled, err := EnabledFresh(inst, name)
	require.NoError(t, err)
	assert.True(t, enabled, "a fresh lookup skips the cache")

	RefreshGlobalFlagsCache(id)
	flags, err = GetFlags(inst)
	require.NoError(t, err)
	assert.Equal(t, true, flags.M[name], "the document is read again once the cache is refreshed")
	require.NotEmpty(t, flags.Sources)
	source := flags.Sources[len(flags.Sources)-1]
	assert.Equal(t, consts.ContextFlagsSettingsID, source.ID())
	assert.Equal(t, doc.Rev(), source.Rev(), "the cache keeps the revision")

	flags, err = GetFlags(inst)
	require.NoError(t, err)
	assert.Equal(t, doc.Rev(), flags.Sources[len(flags.Sources)-1].Rev(), "the cached copy has the revision")
}

func TestRefreshGlobalFlagsCacheWaitsForTheOtherRefresh(t *testing.T) {
	if testing.Short() {
		t.Skip("CouchDB is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)

	const name = "test.locked-flag"
	inst := &instance.Instance{DocID: uuidv7(), ContextName: "flags-" + uuidv7()}
	id := ContextFlagsID(inst.ContextName)
	mu := config.Lock().ReadWrite(prefixer.GlobalPrefixer, "flags/"+id)
	require.NoError(t, mu.Lock())

	done := make(chan struct{})
	go func() {
		RefreshGlobalFlagsCache(id)
		close(done)
	}()
	select {
	case <-done:
		t.Error("the refresh did not wait for the lock")
	case <-time.After(200 * time.Millisecond):
	}

	// Written while the refresh waits: it must read the document after this
	doc := &couchdb.JSONDoc{Type: consts.Settings, M: map[string]interface{}{
		"_id": id,
		name:  []interface{}{map[string]interface{}{"ratio": 1.0, "value": true}},
	}}
	err := couchdb.CreateNamedDocWithDB(prefixer.GlobalPrefixer, doc)
	mu.Unlock()
	<-done
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = couchdb.DeleteDoc(prefixer.GlobalPrefixer, doc)
		RefreshGlobalFlagsCache(id)
	})

	flags, err := GetFlags(inst)
	require.NoError(t, err)
	assert.Equal(t, true, flags.M[name])
	require.NotEmpty(t, flags.Sources)
	assert.Equal(t, doc.Rev(), flags.Sources[len(flags.Sources)-1].Rev())
}
