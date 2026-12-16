package purge_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/search"
	"github.com/cozy/cozy-stack/model/search/purge"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/opensearch"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/cozy/cozy-stack/tests/testutils"
	_ "github.com/cozy/cozy-stack/worker/search" // the purge worker
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCleanInstance(t *testing.T) {
	t.Run("nothing to do when search is off", func(t *testing.T) {
		require.NoError(t, config.UseViper(viper.New()))
		require.NoError(t, purge.CleanInstance(context.Background(), "alice.example.net", "alice-uid"))
	})

	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	useServer := func(t *testing.T, srv *httptest.Server, prefix string) {
		u, err := url.Parse(srv.URL)
		require.NoError(t, err)
		saved := config.GetConfig().Search
		config.GetConfig().Search = opensearch.NewClient(opensearch.Options{URLs: []*url.URL{u}, IndexPrefix: prefix})
		t.Cleanup(func() { config.GetConfig().Search = saved })
	}

	t.Run("starts deleting the docs of the instance in both indices", func(t *testing.T) {
		var mu sync.Mutex
		var paths, queries, bodies []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			data, _ := io.ReadAll(r.Body)
			mu.Lock()
			defer mu.Unlock()
			paths, queries, bodies = append(paths, r.URL.Path), append(queries, r.URL.RawQuery), append(bodies, string(data))
			_, _ = w.Write([]byte(`{"task":"node:1"}`))
		}))
		t.Cleanup(srv.Close)
		useServer(t, srv, "prod")

		require.NoError(t, purge.CleanInstance(context.Background(), "alice.example.net", "alice-uid"))
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, []string{"/prod-files_v1/_delete_by_query", "/prod-share_scopes_v1/_delete_by_query"}, paths)
		require.Len(t, bodies, 2)
		for _, query := range queries {
			assert.Equal(t, "conflicts=proceed&wait_for_completion=false&requests_per_second=1000", query)
		}
		// By instance id: a reused domain is never touched, and the docs
		// indexed before owner_uid by domain
		assert.JSONEq(t, `{"query":{"bool":{"should":[{"term":{"owner_uid":"alice-uid"}},`+
			`{"bool":{"filter":[{"term":{"owner_instance_id":"alice.example.net"}}],"must_not":[{"exists":{"field":"owner_uid"}}]}}]}}}`, bodies[0])
		assert.JSONEq(t, `{"query":{"term":{"owner_instance_id":"alice.example.net"}}}`, bodies[1])
	})

	t.Run("the scopes are kept when another instance holds the domain", func(t *testing.T) {
		var mu sync.Mutex
		var paths []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			paths = append(paths, r.URL.Path)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"task":"node:1"}`))
		}))
		t.Cleanup(srv.Close)
		useServer(t, srv, "")
		inst := testutils.NewSetup(t, t.Name()).GetTestInstance()

		// Destroy purges inline while the instance still exists
		require.NoError(t, purge.CleanInstance(context.Background(), inst.Domain, inst.ID()))
		require.NoError(t, purge.CleanInstance(context.Background(), inst.Domain, "previous-uid"))
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, []string{"/files_v1/_delete_by_query", "/share_scopes_v1/_delete_by_query",
			"/files_v1/_delete_by_query"}, paths)
	})

	t.Run("a failure on the files index still purges the scopes", func(t *testing.T) {
		var mu sync.Mutex
		var paths []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			paths = append(paths, r.URL.Path)
			mu.Unlock()
			if r.URL.Path == "/files_v1/_delete_by_query" {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_, _ = w.Write([]byte(`{"task":"node:1"}`))
		}))
		t.Cleanup(srv.Close)
		useServer(t, srv, "")
		require.Error(t, purge.CleanInstance(context.Background(), "alice.example.net", "alice-uid"))
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, []string{"/files_v1/_delete_by_query", "/share_scopes_v1/_delete_by_query"}, paths)
	})
}

func TestCleanInstanceWithOpenSearch(t *testing.T) {
	osURL := os.Getenv("COZY_TEST_OPENSEARCH_URL")
	if osURL == "" {
		t.Skip("COZY_TEST_OPENSEARCH_URL is not set")
	}
	t.Setenv("COZY_SEARCH_OPENSEARCH_URL", osURL)
	t.Setenv("COZY_SEARCH_OPENSEARCH_INDEX_PREFIX", fmt.Sprintf("test-%d", time.Now().UnixNano()))
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	client := config.GetConfig().Search
	ctx := context.Background()
	require.NoError(t, search.EnsureIndices(ctx, client))

	// A file and the scope of a drive for each instance
	var files, scopes bytes.Buffer
	for _, domain := range []string{"alice.example.net", "bob.example.net"} {
		file := search.FileDocument{ResourceKey: search.Key(domain, "f1"), OwnerInstanceID: domain, DocID: "f1", Type: "file", Name: "a.txt"}
		enc := json.NewEncoder(&files)
		require.NoError(t, enc.Encode(map[string]any{"index": map[string]string{"_id": file.ResourceKey}}))
		require.NoError(t, enc.Encode(file))
		scope := search.ScopeDocument{SharingID: "s-" + domain, OwnerInstanceID: domain, RootDirID: "d1"}
		enc = json.NewEncoder(&scopes)
		require.NoError(t, enc.Encode(map[string]any{"index": map[string]string{"_id": scope.SharingID}}))
		require.NoError(t, enc.Encode(scope))
	}
	require.NoError(t, client.Bulk(ctx, search.FilesIndex, files.Bytes()))
	require.NoError(t, client.Bulk(ctx, search.ScopesIndex, scopes.Bytes()))

	count := func(index, domain string) int {
		var res struct {
			Hits struct {
				Hits []any `json:"hits"`
			} `json:"hits"`
		}
		query := map[string]any{"query": map[string]any{"term": map[string]any{"owner_instance_id": domain}}}
		require.NoError(t, client.Search(ctx, index, query, &res))
		return len(res.Hits.Hits)
	}
	// _delete_by_query only sees the docs after a refresh (1s by default)
	require.Eventually(t, func() bool {
		return count(search.FilesIndex, "alice.example.net") == 1 && count(search.ScopesIndex, "alice.example.net") == 1
	}, 5*time.Second, 200*time.Millisecond)

	// The docs indexed before owner_uid are found by domain
	require.NoError(t, purge.CleanInstance(ctx, "alice.example.net", "alice-uid"))
	require.Eventually(t, func() bool {
		return count(search.FilesIndex, "alice.example.net") == 0 && count(search.ScopesIndex, "alice.example.net") == 0
	}, 10*time.Second, 200*time.Millisecond, "the tasks delete the docs of the instance")
	assert.Equal(t, 1, count(search.FilesIndex, "bob.example.net"), "the docs of other instances are kept")
	assert.Equal(t, 1, count(search.ScopesIndex, "bob.example.net"))
}

func TestScheduleWithOpenSearch(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	osURL := os.Getenv("COZY_TEST_OPENSEARCH_URL")
	if osURL == "" {
		t.Skip("COZY_TEST_OPENSEARCH_URL is not set")
	}
	t.Setenv("COZY_SEARCH_OPENSEARCH_URL", osURL)
	t.Setenv("COZY_SEARCH_OPENSEARCH_INDEX_PREFIX", fmt.Sprintf("test-%d", time.Now().UnixNano()))
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	purgeTriggers := func(domain, ownerUID string) []job.Trigger {
		triggers, err := job.System().GetAllTriggers(prefixer.GlobalPrefixer)
		require.NoError(t, err)
		var found []job.Trigger
		for _, tr := range triggers {
			infos := tr.Infos()
			if infos.WorkerType == purge.WorkerType &&
				(domain == "" || string(infos.Message) == `{"domain":"`+domain+`","owner_uid":"`+ownerUID+`"}`) {
				found = append(found, tr)
			}
		}
		return found
	}
	// Registered first, so it runs after the test instances are destroyed
	t.Cleanup(func() {
		for _, tr := range purgeTriggers("", "") {
			assert.NoError(t, job.System().DeleteTrigger(prefixer.GlobalPrefixer, tr.ID()))
		}
	})
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	client := config.GetConfig().Search
	require.NotNil(t, client)
	ctx := context.Background()
	require.NoError(t, search.EnsureIndices(ctx, client))

	const gone = "gone.example.net"
	var files, scopes bytes.Buffer
	enc := json.NewEncoder(&files)
	for _, doc := range []search.FileDocument{
		{ResourceKey: "k1", OwnerInstanceID: gone, OwnerUID: "gone-uid", DocID: "f1", Type: "file", Name: "a.txt"},
		{ResourceKey: "k2", OwnerInstanceID: gone, DocID: "f2", Type: "file", Name: "legacy.txt"},
		// A new instance with the same domain
		{ResourceKey: "k3", OwnerInstanceID: gone, OwnerUID: "new-uid", DocID: "f3", Type: "file", Name: "b.txt"},
		// The domain of inst held a destroyed instance before it
		{ResourceKey: "k4", OwnerInstanceID: inst.Domain, OwnerUID: "old-uid", DocID: "f4", Type: "file", Name: "c.txt"},
	} {
		require.NoError(t, enc.Encode(map[string]any{"index": map[string]string{"_id": doc.ResourceKey}}))
		require.NoError(t, enc.Encode(doc))
	}
	enc = json.NewEncoder(&scopes)
	for _, domain := range []string{gone, inst.Domain} {
		scope := search.ScopeDocument{SharingID: "s-" + domain, OwnerInstanceID: domain, RootDirID: "d1"}
		require.NoError(t, enc.Encode(map[string]any{"index": map[string]string{"_id": scope.SharingID}}))
		require.NoError(t, enc.Encode(scope))
	}
	require.NoError(t, client.Bulk(ctx, search.FilesIndex, files.Bytes()))
	require.NoError(t, client.Bulk(ctx, search.ScopesIndex, scopes.Bytes()))

	exists := func(index, id string) bool {
		var res struct {
			Docs []struct {
				Found bool `json:"found"`
			} `json:"docs"`
		}
		require.NoError(t, client.Mget(ctx, index, []string{id}, &res))
		return len(res.Docs) == 1 && res.Docs[0].Found
	}
	count := func(index, field, value string) int {
		var res struct {
			Hits struct {
				Hits []any `json:"hits"`
			} `json:"hits"`
		}
		query := map[string]any{"query": map[string]any{"term": map[string]any{field: value}}}
		require.NoError(t, client.Search(ctx, index, query, &res))
		return len(res.Hits.Hits)
	}
	// _delete_by_query only sees the docs after a refresh of each index
	require.Eventually(t, func() bool {
		return count(search.FilesIndex, "owner_instance_id", gone) == 3 &&
			count(search.FilesIndex, "owner_instance_id", inst.Domain) == 1 &&
			count(search.ScopesIndex, "owner_instance_id", gone) == 1 &&
			count(search.ScopesIndex, "owner_instance_id", inst.Domain) == 1
	}, 5*time.Second, 200*time.Millisecond)

	t.Run("a job purges the instance now, and a trigger again after the content jobs", func(t *testing.T) {
		require.NoError(t, purge.Schedule(gone, "gone-uid"))
		found := purgeTriggers(gone, "gone-uid")
		require.Len(t, found, 1)
		assert.Equal(t, "@in", found[0].Infos().Type)
		assert.Equal(t, "1h10m0s", found[0].Infos().Arguments, "after the 1 h timeout of a content job")

		require.Eventually(t, func() bool {
			return !exists(search.FilesIndex, "k1") && !exists(search.FilesIndex, "k2") &&
				!exists(search.ScopesIndex, "s-"+gone)
		}, 15*time.Second, 200*time.Millisecond, "the job deletes the docs of the instance")
		assert.True(t, exists(search.FilesIndex, "k3"), "the docs of a new instance with the domain are kept")
	})

	t.Run("the late run follows the configured timeout of the content jobs", func(t *testing.T) {
		timeout := 3 * time.Hour
		jobs := &config.GetConfig().Jobs
		saved := jobs.Workers
		jobs.Workers = []config.Worker{{WorkerType: search.ContentWorkerType, Timeout: &timeout}}
		t.Cleanup(func() { jobs.Workers = saved })
		require.NoError(t, purge.Schedule("slow.example.net", "slow-uid"))
		found := purgeTriggers("slow.example.net", "slow-uid")
		require.Len(t, found, 1)
		assert.Equal(t, "3h10m0s", found[0].Infos().Arguments)
	})

	t.Run("destroying an instance schedules its purge", func(t *testing.T) {
		destroyed := testutils.NewSetup(t, t.Name()).GetTestInstance()
		require.NoError(t, lifecycle.Destroy(destroyed.Domain))
		assert.Len(t, purgeTriggers(destroyed.Domain, destroyed.ID()), 1)
	})

	t.Run("a reused domain keeps the scopes of its new instance", func(t *testing.T) {
		require.NoError(t, purge.CleanInstance(ctx, inst.Domain, "old-uid"))
		require.Eventually(t, func() bool { return !exists(search.FilesIndex, "k4") },
			10*time.Second, 200*time.Millisecond)
		assert.True(t, exists(search.ScopesIndex, "s-"+inst.Domain))
	})
}
