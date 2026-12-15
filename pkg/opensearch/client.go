// Package opensearch is a small OpenSearch client with only the calls needed
// by the server-side file search.
package opensearch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// A node that fails is skipped for deadTimeout, doubled at each new failure up
// to maxDeadTimeout, as the official Go client does.
const (
	deadTimeout    = time.Minute
	maxDeadTimeout = 30 * time.Minute
)

// Error is an error returned by OpenSearch.
type Error struct {
	Status int
	Type   string
	Reason string
	// DocID is set when the error is about one document of a bulk request.
	DocID string
}

func (e *Error) Error() string {
	if e.DocID != "" {
		return fmt.Sprintf("opensearch: %d %s on %s: %s", e.Status, e.Type, e.DocID, e.Reason)
	}
	return fmt.Sprintf("opensearch: %d %s: %s", e.Status, e.Type, e.Reason)
}

// Options configures the connection to an OpenSearch cluster.
type Options struct {
	URLs        []*url.URL // The nodes of the cluster.
	Username    string
	Password    string
	IndexPrefix string
	Shards      int          // Primary shards of the files index, 1 by default.
	HTTPClient  *http.Client // Defaults to http.DefaultClient.
}

// Client sends requests to an OpenSearch cluster.
type Client struct {
	opts Options
	mu   sync.Mutex
	next uint32     // Counts the requests, to take the nodes in turn.
	dead []deadNode // By node, the zero value while the node answers.
}

// deadNode tells until when a node that failed is skipped.
type deadNode struct {
	until time.Time
	wait  time.Duration // How long it was skipped after its last failure
}

// NewClient returns a client for the given configuration, or nil when search is
// not configured.
func NewClient(opts Options) *Client {
	if len(opts.URLs) == 0 {
		return nil
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = http.DefaultClient
	}
	opts.Shards = max(opts.Shards, 1)
	// OpenSearch does not redirect, and a failed redirect must not send the
	// request to the next node
	httpClient := *opts.HTTPClient
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	// With several nodes, a node that does not answer must leave time to try
	// the next ones
	base := httpClient.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	if t, ok := base.(*http.Transport); ok && len(opts.URLs) > 1 {
		t = t.Clone()
		t.DialContext = (&net.Dialer{Timeout: 2 * time.Second}).DialContext
		httpClient.Transport = t
	}
	opts.HTTPClient = &httpClient
	return &Client{opts: opts, dead: make([]deadNode, len(opts.URLs))}
}

// IndexName returns the name of the index in the cluster, with the prefix.
func (c *Client) IndexName(name string) string {
	if c.opts.IndexPrefix == "" {
		return name
	}
	return c.opts.IndexPrefix + "-" + name
}

// Shards returns the number of primary shards of the files index.
func (c *Client) Shards() int {
	return c.opts.Shards
}

// IndexShards returns the number of primary shards of an existing index.
func (c *Client) IndexShards(ctx context.Context, name string) (int, error) {
	var res map[string]struct {
		Settings struct {
			Index struct {
				NumberOfShards string `json:"number_of_shards"`
			} `json:"index"`
		} `json:"settings"`
	}
	index := c.IndexName(name)
	if err := c.do(ctx, http.MethodGet, "/"+index+"/_settings", "application/json", nil, &res); err != nil {
		return 0, err
	}
	return strconv.Atoi(res[index].Settings.Index.NumberOfShards)
}

// CreateIndex creates an index with the given settings and mappings.
func (c *Client) CreateIndex(ctx context.Context, name string, body any) error {
	return c.doJSON(ctx, http.MethodPut, "/"+c.IndexName(name), body, nil)
}

// DeleteIndex deletes an index. A missing index is not an error.
func (c *Client) DeleteIndex(ctx context.Context, name string) error {
	err := c.do(ctx, http.MethodDelete, "/"+c.IndexName(name), "application/json", nil, nil)
	var osErr *Error
	if errors.As(err, &osErr) && osErr.Status == http.StatusNotFound {
		return nil
	}
	return err
}

// Bulk sends NDJSON actions to an index. The action lines must not set
// _index. OpenSearch answers 200 even when some actions fail, so a failed
// action is returned as an error: one that can be retried (409 for an update
// whose retries on conflict are used up, 429 or 5xx) if there is one, else
// the first one.
func (c *Client) Bulk(ctx context.Context, index string, ndjson []byte) error {
	var res struct {
		Errors bool                        `json:"errors"`
		Items  []map[string]bulkItemResult `json:"items"`
	}
	path := "/" + c.IndexName(index) + "/_bulk"
	if err := c.do(ctx, http.MethodPost, path, "application/x-ndjson", ndjson, &res); err != nil {
		return err
	}
	if !res.Errors {
		return nil
	}
	var first *Error
	for _, item := range res.Items {
		for _, r := range item {
			if r.Error == nil {
				continue
			}
			err := &Error{Status: r.Status, Type: r.Error.Type, Reason: r.Error.Reason, DocID: r.ID}
			if r.Status == http.StatusConflict || r.Status == http.StatusTooManyRequests || r.Status >= 500 {
				return err
			}
			if first == nil {
				first = err
			}
		}
	}
	if first != nil {
		return first
	}
	return &Error{Status: http.StatusInternalServerError, Reason: "bulk failed"}
}

type bulkItemResult struct {
	ID     string     `json:"_id"`
	Status int        `json:"status"`
	Error  *errorBody `json:"error"`
}

// Mget fetches documents of an index by their ids. out receives the raw
// OpenSearch response ({"docs": [...]}). OpenSearch answers 200 even when some
// documents cannot be read, so the first one is returned as an error: it must
// not be taken for a missing document. With includes, the _source of the
// documents only has these fields.
func (c *Client) Mget(ctx context.Context, index string, ids []string, out any, includes ...string) error {
	var raw json.RawMessage
	body := map[string]any{"ids": ids}
	path := "/" + c.IndexName(index) + "/_mget"
	if len(includes) > 0 {
		path += "?_source_includes=" + url.QueryEscape(strings.Join(includes, ","))
	}
	if err := c.doJSON(ctx, http.MethodPost, path, body, &raw); err != nil {
		return err
	}
	var res struct {
		Docs []struct {
			ID    string     `json:"_id"`
			Error *errorBody `json:"error"`
		} `json:"docs"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return err
	}
	for _, doc := range res.Docs {
		if doc.Error != nil {
			return &Error{Status: http.StatusServiceUnavailable, Type: doc.Error.Type, Reason: doc.Error.Reason, DocID: doc.ID}
		}
	}
	return json.Unmarshal(raw, out)
}

// Search runs a search on an index. out receives the raw OpenSearch response.
func (c *Client) Search(ctx context.Context, index string, body, out any) error {
	return c.doJSON(ctx, http.MethodPost, "/"+c.IndexName(index)+"/_search?"+noPartialResults, body, out)
}

// noPartialResults makes a search fail when a shard fails, instead of
// answering 200 with the hits of the other shards only.
const noPartialResults = "allow_partial_search_results=false"

// SearchWithPreference runs a search like Search, on the shard copies chosen
// by preference: the searches with the same preference get the same scores.
func (c *Client) SearchWithPreference(ctx context.Context, index, preference string, body, out any) error {
	path := "/" + c.IndexName(index) + "/_search?" + noPartialResults + "&preference=" + url.QueryEscape(preference)
	return c.doJSON(ctx, http.MethodPost, path, body, out)
}

// DeleteByQuery starts an OpenSearch task that deletes the documents of an
// index matching the query, at most requestsPerSecond documents per second,
// and does not wait for it: the failures of the task are not returned.
func (c *Client) DeleteByQuery(ctx context.Context, index string, query any, requestsPerSecond int) error {
	body := map[string]any{"query": query}
	path := fmt.Sprintf("/%s/_delete_by_query?conflicts=proceed&wait_for_completion=false&requests_per_second=%d",
		c.IndexName(index), requestsPerSecond)
	return c.doJSON(ctx, http.MethodPost, path, body, nil)
}

func (c *Client) doJSON(ctx context.Context, method, path string, body, out any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return c.do(ctx, method, path, "application/json", data, out)
}

func (c *Client) do(ctx context.Context, method, path, contentType string, body []byte, out any) error {
	res, read, err := c.send(ctx, method, path, contentType, body)
	if err != nil {
		return fmt.Errorf("opensearch: %w", err)
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	read(err)
	switch {
	case res.StatusCode >= 300:
		return parseError(res.StatusCode, data)
	case out == nil:
		return nil // A success, even if its answer was not read to the end
	case err != nil:
		return fmt.Errorf("opensearch: %w", err)
	}
	return json.Unmarshal(data, out)
}

// send sends a request to the nodes in turn. A node that fails is skipped for
// a while: it is only tried when the other nodes cannot be reached. Then it is
// in turn again, and taken back when its answer is read. A request is only
// tried on the next node when no connection to the node could be opened:
// nothing was sent, so no write is sent twice. read must be called with the
// error of reading the answer.
func (c *Client) send(ctx context.Context, method, path, contentType string, body []byte) (res *http.Response, read func(error), err error) {
	p, q, _ := strings.Cut(path, "?")
	endpoint := url.URL{Path: p}
	order, seen := c.nodes()
	for _, k := range order {
		u := c.opts.URLs[k].JoinPath(endpoint.EscapedPath())
		u.RawQuery = q
		var connected atomic.Bool
		trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { connected.Store(true) }}
		var req *http.Request
		req, err = http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), method, u.String(), bytes.NewReader(body))
		if err != nil {
			return nil, nil, err
		}
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Accept", "application/json")
		if c.opts.Username != "" {
			req.SetBasicAuth(c.opts.Username, c.opts.Password)
		}
		res, err = c.opts.HTTPClient.Do(req)
		if err == nil {
			return res, func(err error) {
				if err == nil {
					c.revive(k, seen[k])
				} else if ctx.Err() == nil {
					c.fail(k, seen[k]) // The connection was lost while reading
				}
			}, nil
		}
		if ctx.Err() != nil {
			return nil, nil, err
		}
		c.fail(k, seen[k])
		if connected.Load() {
			return nil, nil, err
		}
	}
	return nil, nil, err
}

// nodes returns the nodes to try for a request: those that answer or whose
// time to be skipped is over, in turn from the next one, then the skipped
// ones, from the one whose time ends first. seen is, by node, the end of its
// time to be skipped when the request picked it.
func (c *Client) nodes() (order []int, seen []time.Time) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	turn := c.next
	c.next++
	seen = make([]time.Time, len(c.dead))
	var live, skipped []int
	for k, d := range c.dead {
		seen[k] = d.until
		if d.until.After(now) {
			skipped = append(skipped, k)
		} else {
			live = append(live, k)
		}
	}
	slices.SortFunc(skipped, func(a, b int) int { return seen[a].Compare(seen[b]) })
	if len(live) == 0 {
		return skipped, seen
	}
	// In turn among the live nodes only, so that a skipped node's turns are
	// shared by all the others
	start := int(turn % uint32(len(live)))
	return slices.Concat(live[start:], live[:start], skipped), seen
}

// fail skips a node that failed, for longer at each new failure. It does
// nothing when the node has changed since the request picked it: the requests
// that fail together count as one failure.
func (c *Client) fail(k int, seen time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	d := &c.dead[k]
	if !d.until.Equal(seen) {
		return
	}
	d.wait = min(max(2*d.wait, deadTimeout), maxDeadTimeout)
	d.until = time.Now().Add(d.wait)
}

// revive takes back a node that answered, unless it has changed since the
// request picked it: an older answer does not clear a newer failure.
func (c *Client) revive(k int, seen time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dead[k].until.Equal(seen) {
		c.dead[k] = deadNode{}
	}
}

type errorBody struct {
	Type   string `json:"type"`
	Reason string `json:"reason"`
}

func parseError(status int, data []byte) error {
	data = data[:min(len(data), 64*1024)]
	var body struct {
		Error json.RawMessage `json:"error"`
	}
	e := &Error{Status: status, Reason: strings.TrimSpace(string(data))}
	if json.Unmarshal(data, &body) != nil || len(body.Error) == 0 {
		return e
	}
	var detail errorBody
	if json.Unmarshal(body.Error, &detail) == nil {
		e.Type = detail.Type
		e.Reason = detail.Reason
	} else {
		// Some errors (e.g. 404 on an unknown route) are a plain string
		_ = json.Unmarshal(body.Error, &e.Reason)
	}
	return e
}
