package search

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/opensearch"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestIndicesWithOpenSearch needs a real OpenSearch, given by
// COZY_TEST_OPENSEARCH_URL. It fails in CI without it, so that the variable
// cannot be dropped silently from the workflow.
func TestIndicesWithOpenSearch(t *testing.T) {
	url := os.Getenv("COZY_TEST_OPENSEARCH_URL")
	if url == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("COZY_TEST_OPENSEARCH_URL is not set in CI")
		}
		t.Skip("COZY_TEST_OPENSEARCH_URL is not set")
	}
	v := viper.New()
	v.Set("search.opensearch.url", url)
	v.Set("search.opensearch.index_prefix", fmt.Sprintf("test-%d", time.Now().UnixNano()))
	v.Set("search.opensearch.shards", 2)
	require.NoError(t, config.UseViper(v))
	client := config.GetConfig().Search
	deleteTestIndices(t, client)
	ctx := context.Background()

	require.NoError(t, EnsureIndices(ctx, client))
	require.NoError(t, EnsureIndices(ctx, client), "creating existing indices is not an error")
	shards := func(name string) int {
		n, err := client.IndexShards(ctx, name)
		require.NoError(t, err)
		return n
	}
	assert.Equal(t, 2, shards(FilesIndex))
	assert.Equal(t, 1, shards(ScopesIndex), "the scopes index keeps 1 shard")
	v.Set("search.opensearch.shards", 3)
	require.NoError(t, config.UseViper(v))
	require.NoError(t, EnsureIndices(ctx, config.GetConfig().Search), "other shards in the config are not an error")
	assert.Equal(t, 2, shards(FilesIndex), "an existing index keeps its shards")

	doc := FileDocument{
		ResourceKey: "alice.example.net:f1", OwnerInstanceID: "alice.example.net",
		DocID: "f1", DirID: "d1", ScopedDirKey: "alice.example.net:d1",
		Type: "file", Name: "Quarterly Réport.pdf", Mime: "application/pdf", Class: "pdf",
		UpdatedAt: "2026-11-15T10:00:00Z",
	}
	var ndjson bytes.Buffer
	enc := json.NewEncoder(&ndjson)
	require.NoError(t, enc.Encode(map[string]any{"index": map[string]string{"_id": doc.ResourceKey}}))
	require.NoError(t, enc.Encode(doc))
	require.NoError(t, enc.Encode(map[string]any{"index": map[string]string{"_id": "alice.example.net:f2"}}))
	require.NoError(t, enc.Encode(map[string]any{
		"resource_key": "alice.example.net:f2", "name": "Scan.pdf", "lang": "fr", "content_md5": "v1:abc",
		"content": map[string]any{
			"fr":  "Veuillez trouver les factures de l'école",
			"en":  "John’s invoices",
			"it":  "Le fatture dell'azienda",
			"und": "Thành phố Hồ Chí Minh",
		},
	}))
	require.NoError(t, client.Bulk(ctx, FilesIndex, ndjson.Bytes()))

	countIn := func(field, text string) int {
		query := map[string]any{"query": map[string]any{"match": map[string]any{
			field: map[string]any{"query": text, "minimum_should_match": "75%"},
		}}}
		var res struct {
			Hits struct {
				Hits []struct {
					ID string `json:"_id"`
				} `json:"hits"`
			} `json:"hits"`
		}
		assert.NoError(t, client.Search(ctx, FilesIndex, query, &res))
		return len(res.Hits.Hits)
	}
	count := func(text string) int { return countIn("name", text) }

	// Documents are searchable after the next refresh (1s by default)
	require.Eventually(t, func() bool { return count("report") == 1 && countIn("content.fr", "facture") == 1 }, 5*time.Second, 200*time.Millisecond,
		"a word longer than the grams, without its accent, matches the name")
	assert.Equal(t, 1, count("QUART"))
	assert.Equal(t, 0, count("zzz"))
	assert.Equal(t, 0, count("invoice"))
	assert.Equal(t, 1, countIn("content.fr", "facture"), "the content is stemmed")
	assert.Equal(t, 1, countIn("content.fr", "ecole"), "the article is cut and the accent folded")
	assert.Equal(t, 1, countIn("content.fr.exact", "école"))
	assert.Equal(t, 1, countIn("content.en", "john"), "the possessive is cut")
	assert.Equal(t, 1, countIn("content.it", "azienda"), "the Italian article is cut")
	assert.Equal(t, 1, countIn("content.und", "thanh pho"), "the other languages are folded, not stemmed")
	assert.Equal(t, 0, countIn("content.fr.exact", "facture"), "the exact field is not stemmed")

	require.NoError(t, RecreateIndices(ctx))
	assert.Equal(t, 3, shards(FilesIndex), "a recreated index takes the shards of the config")
	assert.Equal(t, 1, shards(ScopesIndex))
	assert.Equal(t, 0, count("report"), "a recreated index is empty")

	// A bulk request on a missing index makes OpenSearch create it with its own settings
	require.NoError(t, client.DeleteIndex(ctx, FilesIndex))
	require.NoError(t, client.Bulk(ctx, FilesIndex, ndjson.Bytes()))
	assert.Equal(t, 1, shards(FilesIndex))
	require.NoError(t, RecreateIndices(ctx))
	assert.Equal(t, 3, shards(FilesIndex))
	unknown := `{"index":{"_id":"x"}}` + "\n" + `{"unknown":"field"}` + "\n"
	assert.Error(t, client.Bulk(ctx, FilesIndex, []byte(unknown)), "the recreated index has the strict mapping")
}

// deleteTestIndices deletes the indices of a test client at the end of the
// test, so that they do not pile up on a local OpenSearch.
func deleteTestIndices(t *testing.T, client *opensearch.Client) {
	t.Cleanup(func() {
		for _, name := range []string{FilesIndex, ScopesIndex} {
			require.NoError(t, client.DeleteIndex(context.Background(), name))
		}
	})
}
