package opensearch

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type recorded struct {
	method, path, query, contentType, user, pass string
	body                                         string
}

// newTestClient starts a fake OpenSearch that records the request and
// answers with the given status and body.
func newTestClient(t *testing.T, status int, answer string) (*Client, *recorded) {
	t.Helper()
	rec := &recorded{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rec.method, rec.path, rec.query = r.Method, r.URL.Path, r.URL.RawQuery
		rec.contentType, rec.body = r.Header.Get("Content-Type"), string(body)
		rec.user, rec.pass, _ = r.BasicAuth()
		w.WriteHeader(status)
		_, _ = w.Write([]byte(answer))
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	return NewClient(Options{
		URLs:        []*url.URL{u},
		HTTPClient:  srv.Client(),
		Username:    "admin",
		Password:    "secret",
		IndexPrefix: "test",
	}), rec
}

func TestNewClientWithoutURL(t *testing.T) {
	assert.Nil(t, NewClient(Options{}))
}

func TestShards(t *testing.T) {
	urls := []*url.URL{{Scheme: "http", Host: "localhost:9200"}}
	assert.Equal(t, 1, NewClient(Options{URLs: urls}).Shards(), "1 by default")
	assert.Equal(t, 6, NewClient(Options{URLs: urls, Shards: 6}).Shards())
}

func TestCreateIndex(t *testing.T) {
	c, rec := newTestClient(t, 200, `{"acknowledged":true}`)
	err := c.CreateIndex(context.Background(), "files_v1", map[string]any{"settings": map[string]int{"number_of_shards": 1}})
	require.NoError(t, err)
	assert.Equal(t, http.MethodPut, rec.method)
	assert.Equal(t, "/test-files_v1", rec.path)
	assert.Equal(t, "application/json", rec.contentType)
	assert.Equal(t, "admin", rec.user)
	assert.Equal(t, "secret", rec.pass)
	assert.JSONEq(t, `{"settings":{"number_of_shards":1}}`, rec.body)
}

func TestIndexShards(t *testing.T) {
	c, rec := newTestClient(t, 200, `{"test-files_v1":{"settings":{"index":{"number_of_shards":"6"}}}}`)
	shards, err := c.IndexShards(context.Background(), "files_v1")
	require.NoError(t, err)
	assert.Equal(t, 6, shards)
	assert.Equal(t, http.MethodGet, rec.method)
	assert.Equal(t, "/test-files_v1/_settings", rec.path)
	assert.Empty(t, rec.body)
}

func TestDeleteIndex(t *testing.T) {
	c, rec := newTestClient(t, 200, `{"acknowledged":true}`)
	require.NoError(t, c.DeleteIndex(context.Background(), "files_v1"))
	assert.Equal(t, http.MethodDelete, rec.method)
	assert.Equal(t, "/test-files_v1", rec.path)

	c, _ = newTestClient(t, 404, `{"error":{"type":"index_not_found_exception"},"status":404}`)
	require.NoError(t, c.DeleteIndex(context.Background(), "files_v1"), "a missing index is not an error")

	c, _ = newTestClient(t, 403, `{"error":{"type":"security_exception"},"status":403}`)
	require.Error(t, c.DeleteIndex(context.Background(), "files_v1"))
}

func TestSearch(t *testing.T) {
	c, rec := newTestClient(t, 200, `{"hits":{"hits":[{"_id":"a"}]}}`)
	var out struct {
		Hits struct {
			Hits []struct {
				ID string `json:"_id"`
			} `json:"hits"`
		} `json:"hits"`
	}
	require.NoError(t, c.Search(context.Background(), "files_v1", map[string]any{"size": 20}, &out))
	assert.Equal(t, "/test-files_v1/_search", rec.path)
	assert.Equal(t, "allow_partial_search_results=false", rec.query)
	assert.JSONEq(t, `{"size":20}`, rec.body)
	require.Len(t, out.Hits.Hits, 1)
	assert.Equal(t, "a", out.Hits.Hits[0].ID)

	require.NoError(t, c.SearchWithPreference(context.Background(), "files_v1", "bob.example.net", map[string]any{"size": 20}, &out))
	assert.Equal(t, "/test-files_v1/_search", rec.path)
	assert.Equal(t, "allow_partial_search_results=false&preference=bob.example.net", rec.query)
}

func TestMget(t *testing.T) {
	c, rec := newTestClient(t, 200, `{"docs":[{"_id":"a","found":true}]}`)
	var out map[string]any
	require.NoError(t, c.Mget(context.Background(), "share_scopes_v1", []string{"a", "b"}, &out))
	assert.Equal(t, "/test-share_scopes_v1/_mget", rec.path)
	assert.JSONEq(t, `{"ids":["a","b"]}`, rec.body)
	assert.Contains(t, out, "docs")

	t.Run("a document that cannot be read is an error", func(t *testing.T) {
		c, _ := newTestClient(t, 200, `{"docs":[{"_id":"a","found":false},
			{"_id":"b","error":{"type":"no_shard_available_action_exception","reason":"No shard available"}}]}`)
		err := c.Mget(context.Background(), "share_scopes_v1", []string{"a", "b"}, &out)
		var osErr *Error
		require.True(t, errors.As(err, &osErr))
		assert.Equal(t, "no_shard_available_action_exception", osErr.Type)
		assert.Equal(t, "No shard available", osErr.Reason)
		assert.Equal(t, "b", osErr.DocID)
	})
}

func TestDeleteByQuery(t *testing.T) {
	c, rec := newTestClient(t, 200, `{"task":"node:42"}`)
	query := map[string]any{"term": map[string]string{"owner_instance_id": "alice.example.net"}}
	require.NoError(t, c.DeleteByQuery(context.Background(), "files_v1", query, 500))
	assert.Equal(t, "/test-files_v1/_delete_by_query", rec.path)
	assert.Equal(t, "conflicts=proceed&wait_for_completion=false&requests_per_second=500", rec.query)
	assert.JSONEq(t, `{"query":{"term":{"owner_instance_id":"alice.example.net"}}}`, rec.body)
}

func TestBulk(t *testing.T) {
	ndjson := []byte("{\"index\":{\"_id\":\"a\"}}\n{\"name\":\"a.txt\"}\n")

	t.Run("success", func(t *testing.T) {
		c, rec := newTestClient(t, 200, `{"errors":false,"items":[{"index":{"status":201}}]}`)
		require.NoError(t, c.Bulk(context.Background(), "files_v1", ndjson))
		assert.Equal(t, "/test-files_v1/_bulk", rec.path)
		assert.Equal(t, "application/x-ndjson", rec.contentType)
		assert.Equal(t, string(ndjson), rec.body)
	})

	t.Run("a failed item is an error", func(t *testing.T) {
		c, _ := newTestClient(t, 200, `{"errors":true,"items":[
			{"index":{"status":201}},
			{"index":{"_id":"b","status":400,"error":{"type":"mapper_parsing_exception","reason":"failed to parse"}}}]}`)
		err := c.Bulk(context.Background(), "files_v1", ndjson)
		var osErr *Error
		require.True(t, errors.As(err, &osErr))
		assert.Equal(t, 400, osErr.Status)
		assert.Equal(t, "mapper_parsing_exception", osErr.Type)
		assert.Equal(t, "failed to parse", osErr.Reason)
		assert.Equal(t, "b", osErr.DocID)
	})

	t.Run("a failed item that can be retried comes first", func(t *testing.T) {
		c, _ := newTestClient(t, 200, `{"errors":true,"items":[
			{"index":{"_id":"b","status":400,"error":{"type":"mapper_parsing_exception","reason":"failed to parse"}}},
			{"index":{"_id":"c","status":429,"error":{"type":"es_rejected_execution_exception","reason":"queue full"}}}]}`)
		err := c.Bulk(context.Background(), "files_v1", ndjson)
		var osErr *Error
		require.True(t, errors.As(err, &osErr))
		assert.Equal(t, 429, osErr.Status)
		assert.Equal(t, "c", osErr.DocID)
	})

	t.Run("a conflict left after the retries comes first", func(t *testing.T) {
		c, _ := newTestClient(t, 200, `{"errors":true,"items":[
			{"update":{"_id":"b","status":400,"error":{"type":"mapper_parsing_exception","reason":"failed to parse"}}},
			{"update":{"_id":"c","status":409,"error":{"type":"version_conflict_engine_exception","reason":"conflict"}}}]}`)
		err := c.Bulk(context.Background(), "files_v1", ndjson)
		var osErr *Error
		require.True(t, errors.As(err, &osErr))
		assert.Equal(t, 409, osErr.Status)
		assert.Equal(t, "c", osErr.DocID)
	})
}

func TestErrors(t *testing.T) {
	cases := []struct {
		name, answer, typ, reason string
		status                    int
	}{
		{"object error", `{"error":{"type":"resource_already_exists_exception","reason":"index exists"},"status":400}`,
			"resource_already_exists_exception", "index exists", 400},
		{"string error", `{"error":"Incorrect HTTP method","status":405}`, "", "Incorrect HTTP method", 405},
		{"not JSON", `Too Many Requests`, "", "Too Many Requests", 429},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := newTestClient(t, tc.status, tc.answer)
			err := c.CreateIndex(context.Background(), "files_v1", map[string]any{})
			var osErr *Error
			require.True(t, errors.As(err, &osErr))
			assert.Equal(t, tc.status, osErr.Status)
			assert.Equal(t, tc.typ, osErr.Type)
			assert.Equal(t, tc.reason, osErr.Reason)
		})
	}

	t.Run("connection refused", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		srv.Close()
		u, err := url.Parse(srv.URL)
		require.NoError(t, err)
		err = NewClient(Options{URLs: []*url.URL{u}}).CreateIndex(context.Background(), "files_v1", map[string]any{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "opensearch:")
	})
}

func TestNodes(t *testing.T) {
	parse := func(raw string) *url.URL {
		u, err := url.Parse(raw)
		require.NoError(t, err)
		return u
	}
	node := func(h http.HandlerFunc) *url.URL {
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		return parse(srv.URL)
	}
	counted := func(sent *atomic.Int32) *url.URL {
		return node(func(w http.ResponseWriter, r *http.Request) {
			sent.Add(1)
			_, _ = w.Write([]byte(`{}`))
		})
	}
	var sent atomic.Int32
	alive := counted(&sent)
	// Reads the request, and closes the connection instead of answering
	broken := node(func(w http.ResponseWriter, r *http.Request) {
		panic(http.ErrAbortHandler)
	})
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	down := parse(closed.URL)

	newClient := func(urls ...*url.URL) *Client {
		sent.Store(0)
		return NewClient(Options{URLs: urls})
	}
	create := func(c *Client) error {
		return c.CreateIndex(context.Background(), "files_v1", map[string]any{})
	}

	t.Run("the requests go to the nodes in turn", func(t *testing.T) {
		var a, b atomic.Int32
		c := newClient(counted(&a), counted(&b))
		for range 4 {
			require.NoError(t, create(c))
		}
		assert.EqualValues(t, 2, a.Load())
		assert.EqualValues(t, 2, b.Load())
	})

	t.Run("the next nodes are tried when it cannot connect, and skipped after", func(t *testing.T) {
		c := newClient(down, down, alive)
		require.NoError(t, create(c))
		assert.EqualValues(t, 1, sent.Load())
		require.NoError(t, create(c))
		assert.EqualValues(t, 2, sent.Load())
		assert.Equal(t, deadTimeout, c.dead[0].wait)
		assert.Equal(t, deadTimeout, c.dead[1].wait)
	})

	t.Run("the turns of a skipped node are shared by the others", func(t *testing.T) {
		var a, b atomic.Int32
		c := newClient(counted(&a), down, counted(&b))
		c.dead[1] = deadNode{until: time.Now().Add(time.Minute), wait: deadTimeout}
		for range 6 {
			require.NoError(t, create(c))
		}
		assert.EqualValues(t, 3, a.Load())
		assert.EqualValues(t, 3, b.Load())
	})

	t.Run("the nodes after the last one are the first ones", func(t *testing.T) {
		c := newClient(alive, down)
		c.next = 1
		require.NoError(t, create(c))
	})

	t.Run("a skipped node gets no request until its time is over, then is taken back", func(t *testing.T) {
		var a, b atomic.Int32
		c := newClient(counted(&a), counted(&b))
		c.dead[0] = deadNode{until: time.Now().Add(time.Minute), wait: deadTimeout}
		require.NoError(t, create(c))
		require.NoError(t, create(c))
		assert.EqualValues(t, 0, a.Load())
		c.dead[0].until = time.Now()
		require.NoError(t, create(c))
		assert.EqualValues(t, 1, a.Load())
		assert.Equal(t, deadNode{}, c.dead[0])
	})

	t.Run("a skipped node is tried when the others cannot connect", func(t *testing.T) {
		c := newClient(alive, down)
		c.dead[0] = deadNode{until: time.Now().Add(time.Minute), wait: deadTimeout}
		require.NoError(t, create(c))
		assert.EqualValues(t, 1, sent.Load())
		assert.Equal(t, deadNode{}, c.dead[0])
	})

	t.Run("when all nodes are skipped, they are tried from the first one back", func(t *testing.T) {
		var a, b atomic.Int32
		c := newClient(counted(&a), counted(&b))
		c.dead[0] = deadNode{until: time.Now().Add(2 * time.Minute), wait: deadTimeout}
		c.dead[1] = deadNode{until: time.Now().Add(time.Minute), wait: deadTimeout}
		require.NoError(t, create(c))
		assert.EqualValues(t, 0, a.Load())
		assert.EqualValues(t, 1, b.Load())
	})

	t.Run("when all nodes are skipped, the next one is tried when the first one back cannot connect", func(t *testing.T) {
		c := newClient(down, alive)
		c.dead[0] = deadNode{until: time.Now().Add(time.Minute), wait: deadTimeout}
		c.dead[1] = deadNode{until: time.Now().Add(2 * time.Minute), wait: deadTimeout}
		require.NoError(t, create(c))
		assert.EqualValues(t, 1, sent.Load())
		assert.Equal(t, deadNode{}, c.dead[1])
	})

	t.Run("a node is skipped twice as long at each failure, up to 30 minutes", func(t *testing.T) {
		c := newClient(down)
		failAgain := func() { c.fail(0, c.dead[0].until) }
		failAgain()
		failAgain()
		assert.Equal(t, 2*deadTimeout, c.dead[0].wait)
		assert.WithinDuration(t, time.Now().Add(2*deadTimeout), c.dead[0].until, time.Second)
		for range 10 {
			failAgain()
		}
		assert.Equal(t, maxDeadTimeout, c.dead[0].wait)
		assert.WithinDuration(t, time.Now().Add(maxDeadTimeout), c.dead[0].until, time.Second)
	})

	t.Run("the requests that fail together count as one failure", func(t *testing.T) {
		c := newClient(down)
		c.fail(0, time.Time{})
		c.fail(0, time.Time{})
		assert.Equal(t, deadTimeout, c.dead[0].wait)
		assert.WithinDuration(t, time.Now().Add(deadTimeout), c.dead[0].until, time.Second)
	})

	t.Run("a skipped node that fails again goes after the others", func(t *testing.T) {
		c := newClient(broken, alive)
		c.dead[0] = deadNode{until: time.Now().Add(time.Minute), wait: deadTimeout}
		c.dead[1] = deadNode{until: time.Now().Add(90 * time.Second), wait: deadTimeout}
		require.Error(t, create(c))
		require.NoError(t, create(c))
		assert.EqualValues(t, 1, sent.Load())
		assert.Equal(t, 2*deadTimeout, c.dead[0].wait)
	})

	t.Run("a redirected request is not sent again", func(t *testing.T) {
		var puts atomic.Int32
		redirect := node(func(w http.ResponseWriter, r *http.Request) {
			puts.Add(1)
			http.Redirect(w, r, closed.URL+"/status", http.StatusSeeOther)
		})
		c := newClient(redirect, alive)
		require.Error(t, create(c))
		assert.EqualValues(t, 1, puts.Load())
		assert.EqualValues(t, 0, sent.Load())
	})

	t.Run("a node that cannot be reached through its proxy is skipped", func(t *testing.T) {
		// One proxy cannot be reached, the other refuses the tunnel to the node
		refusing := node(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		})
		for _, proxy := range []*url.URL{down, refusing} {
			behindProxy := parse("https://node.test:9200")
			viaProxy := func(r *http.Request) (*url.URL, error) {
				if r.URL.Host == behindProxy.Host {
					return proxy, nil
				}
				return nil, nil
			}
			sent.Store(0)
			c := NewClient(Options{
				URLs:       []*url.URL{behindProxy, alive},
				HTTPClient: &http.Client{Transport: &http.Transport{Proxy: viaProxy}},
			})
			require.NoError(t, create(c))
			assert.EqualValues(t, 1, sent.Load())
			assert.Equal(t, deadTimeout, c.dead[0].wait)
		}
	})

	t.Run("a node that loses the connection while answering is skipped, and the request is not sent again", func(t *testing.T) {
		cut := node(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte(`{"hits":`))
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		})
		c := newClient(cut, alive)
		var out map[string]any
		require.Error(t, c.Search(context.Background(), "files_v1", map[string]any{}, &out))
		assert.EqualValues(t, 0, sent.Load())
		assert.Equal(t, deadTimeout, c.dead[0].wait)
	})

	t.Run("an older answer does not take back a node that failed since", func(t *testing.T) {
		c := newClient(down)
		c.fail(0, time.Time{})
		c.revive(0, time.Time{})
		assert.Equal(t, deadTimeout, c.dead[0].wait)
	})

	t.Run("a request that was sent is not sent again", func(t *testing.T) {
		c := newClient(broken, alive)
		require.Error(t, create(c))
		assert.EqualValues(t, 0, sent.Load())
		// But the next one goes to the next node
		require.NoError(t, create(c))
	})

	t.Run("no node answers", func(t *testing.T) {
		require.ErrorContains(t, create(newClient(down, down)), "opensearch:")
	})

	t.Run("a canceled request does not skip the node", func(t *testing.T) {
		c := newClient(alive, down)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		require.ErrorIs(t, c.CreateIndex(ctx, "files_v1", map[string]any{}), context.Canceled)
		assert.Equal(t, deadNode{}, c.dead[0])
	})
}
