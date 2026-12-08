package search

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/cozy/cozy-stack/pkg/opensearch"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAdminWithoutSearch(t *testing.T) {
	require.NoError(t, config.UseViper(viper.New())) // no search section
	inst := &instance.Instance{Domain: "alice.example.net"}
	assert.ErrorIs(t, Enable(context.Background(), inst), ErrNotConfigured)
	assert.ErrorIs(t, Reset(context.Background(), inst), ErrNotConfigured)
	assert.ErrorIs(t, RecreateIndices(context.Background()), ErrNotConfigured)
	_, err := GetStatus(inst)
	assert.ErrorIs(t, err, ErrNotConfigured)
}

func TestRecreateIndicesRetries(t *testing.T) {
	// The first create of the files index finds it created again by a bulk
	var requests []string
	filesCreates := 0
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodPut && r.URL.Path == "/files_v1" {
			filesCreates++
			if filesCreates == 1 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"type":"resource_already_exists_exception","reason":"r"},"status":400}`))
				return
			}
		}
		_, _ = w.Write([]byte(`{"acknowledged":true}`))
	}))
	t.Cleanup(fake.Close)
	saved := config.GetConfig().Search
	u, _ := url.Parse(fake.URL)
	config.GetConfig().Search = opensearch.NewClient(opensearch.Options{URLs: []*url.URL{u}})
	t.Cleanup(func() { config.GetConfig().Search = saved })

	require.NoError(t, RecreateIndices(context.Background()))
	assert.Equal(t, []string{
		"DELETE /files_v1", "PUT /files_v1", "DELETE /files_v1", "PUT /files_v1",
		"DELETE /share_scopes_v1", "PUT /share_scopes_v1",
	}, requests)
}

func TestNoTriggerWithoutSearch(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	t.Setenv("COZY_SEARCH_OPENSEARCH_URL", "")
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	require.Nil(t, config.GetConfig().Search)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	assert.False(t, job.HasSearchTrigger(inst), "an instance created without search has no trigger")
}

func TestAdmin(t *testing.T) {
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
	// Created while search is configured: it gets the trigger
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	client := config.GetConfig().Search
	ctx := context.Background()
	log := logger.WithNamespace("search-test")

	var pushes int
	pushJob = func(*instance.Instance) error { pushes++; return nil }
	t.Cleanup(func() { pushJob = defaultPushJob })

	t.Run("new instances get the trigger", func(t *testing.T) {
		assert.True(t, job.HasSearchTrigger(inst))
	})

	t.Run("the first job creates the missing indices with their mappings", func(t *testing.T) {
		createTextFile(t, inst, consts.RootDirID, "Quarterly report.pdf")
		require.NoError(t, Index(ctx, inst, log))
		query := map[string]any{"query": map[string]any{"match": map[string]any{"name.exact": "quarterly report.pdf"}}}
		require.Eventually(t, func() bool {
			var res struct {
				Hits struct {
					Hits []any `json:"hits"`
				} `json:"hits"`
			}
			// name.exact only exists with our mapping, not a dynamic one
			return client.Search(ctx, FilesIndex, query, &res) == nil && len(res.Hits.Hits) == 1
		}, 5*time.Second, 200*time.Millisecond)
	})

	t.Run("status", func(t *testing.T) {
		status, err := GetStatus(inst)
		require.NoError(t, err)
		assert.True(t, status.Trigger)
		assert.NotEmpty(t, status.LastSeq)
	})

	searchTriggers := func() []job.Trigger {
		triggers, err := job.System().GetAllTriggers(inst)
		require.NoError(t, err)
		var found []job.Trigger
		for _, tr := range triggers {
			if tr.Infos().WorkerType == WorkerType {
				found = append(found, tr)
			}
		}
		return found
	}

	t.Run("enable adds the trigger once to an instance created before search", func(t *testing.T) {
		for _, tr := range searchTriggers() {
			require.NoError(t, job.System().DeleteTrigger(inst, tr.ID()))
		}
		require.False(t, job.HasSearchTrigger(inst))
		pushes = 0
		require.NoError(t, Enable(ctx, inst))
		require.NoError(t, Enable(ctx, inst))
		assert.Equal(t, 2, pushes)
		assert.Len(t, searchTriggers(), 1)
	})

	t.Run("reset indexes the instance again in place", func(t *testing.T) {
		kept := createTextFile(t, inst, consts.RootDirID, "kept.txt")
		gone := createTextFile(t, inst, consts.RootDirID, "gone.txt")
		require.NoError(t, couchdb.DeleteDoc(inst, gone))
		require.NoError(t, Index(ctx, inst, log))
		// Documents that are not those of the files any more
		for _, id := range []string{kept.ID(), gone.ID()} {
			source, err := json.Marshal(FileDocument{ResourceKey: Key(inst.Domain, id), OwnerInstanceID: inst.Domain,
				DocID: id, DirID: consts.RootDirID, Type: consts.FileType, Name: "stale.txt"})
			require.NoError(t, err)
			ndjson := fmt.Sprintf(`{"index":{"_id":%q}}`+"\n%s\n", Key(inst.Domain, id), source)
			require.NoError(t, client.Bulk(ctx, FilesIndex, []byte(ndjson)))
		}
		sharingsSeq := func() string {
			cp, err := couchdb.LoadCheckpoint(inst, consts.Sharings, sharingsCheckpointDocID)
			require.NoError(t, err)
			return cp.LastSeq
		}
		require.NotEmpty(t, sharingsSeq())

		pushes = 0
		require.NoError(t, Reset(ctx, inst))
		assert.Equal(t, 1, pushes)
		status, err := GetStatus(inst)
		require.NoError(t, err)
		assert.Empty(t, status.LastSeq)
		assert.Empty(t, sharingsSeq(), "the scope docs are rebuilt from the sharings feed")
		assert.Len(t, indexed(t, client, inst.Domain, kept.ID(), gone.ID()), 2, "the reset deletes nothing itself")

		// The job pushed by the reset
		require.NoError(t, Index(ctx, inst, log))
		docs := indexed(t, client, inst.Domain, kept.ID(), gone.ID())
		require.Len(t, docs, 1, "the tombstone of the deleted file is in the feed")
		assert.Equal(t, "kept.txt", docs[kept.ID()]["name"])
	})
}
