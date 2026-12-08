package config

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/pkg/opensearch"
	"github.com/cozy/cozy-stack/pkg/tlsclient"
	"github.com/spf13/viper"
)

var indexPrefixPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

func makeSearch(v *viper.Viper) (*opensearch.Client, error) {
	var nodes []string
	if raw := v.GetString("search.opensearch.url"); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			p := strings.TrimSpace(part)
			if len(nodes) > 0 && !strings.HasPrefix(p, "http://") && !strings.HasPrefix(p, "https://") {
				// Not a new node: a comma in the URL, as older configs may have
				nodes[len(nodes)-1] += "," + part
				continue
			}
			nodes = append(nodes, part)
		}
	} else {
		nodes = v.GetStringSlice("search.opensearch.url") // A YAML list
	}
	if len(nodes) == 0 {
		return nil, nil
	}
	var urls []*url.URL
	for i, node := range nodes {
		u, err := url.Parse(strings.TrimSpace(node))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || strings.Contains(u.Host, ",") {
			// Not the URL itself, which can hold a password
			return nil, fmt.Errorf("invalid search.opensearch.url config: node %d", i+1)
		}
		if u.RawQuery != "" || u.ForceQuery {
			return nil, fmt.Errorf("invalid search.opensearch.url config: query strings are unsupported")
		}
		urls = append(urls, u)
	}
	prefix := v.GetString("search.opensearch.index_prefix")
	if prefix != "" && !indexPrefixPattern.MatchString(prefix) {
		return nil, fmt.Errorf("invalid search.opensearch.index_prefix config: %q", prefix)
	}
	shards := v.GetInt("search.opensearch.shards")
	if v.IsSet("search.opensearch.shards") && shards < 1 {
		return nil, fmt.Errorf("invalid search.opensearch.shards config: %q", v.GetString("search.opensearch.shards"))
	}
	client, _, err := tlsclient.NewHTTPClient(tlsclient.HTTPEndpoint{
		Timeout:    10 * time.Second,
		RootCAFile: v.GetString("search.opensearch.root_ca"),
	})
	if err != nil {
		return nil, err
	}
	return opensearch.NewClient(opensearch.Options{
		URLs:        urls,
		Username:    v.GetString("search.opensearch.username"),
		Password:    v.GetString("search.opensearch.password"),
		IndexPrefix: prefix,
		Shards:      shards,
		HTTPClient:  client,
	}), nil
}
