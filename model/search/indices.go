package search

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/cozy/cozy-stack/pkg/opensearch"
)

// filenameFold maps, before the names are cut in n-grams, the common letters
// that asciifolding folds to two letters (cut first, "straße" would not match
// "strasse") and the Cyrillic ё. The Greek accents are folded by
// greek_lowercase. The names are composed (NFC) before they are indexed.
var filenameFold = []string{
	"ß=>ss", "ẞ=>SS", "æ=>ae", "Æ=>AE", "œ=>oe", "Œ=>OE", "þ=>th", "Þ=>TH",
	"ё=>е", "Ё=>Е",
}

// contentLangs are the languages whose content is stemmed (ADR 015), each in
// its field content.<code>. The text of another language goes to content.und,
// with its words as written.
var contentLangs = []struct {
	code     string
	stemmers []string // languages of the stemmer filter of OpenSearch, in order
	articles []string // cut by an elision filter before the stemmers ("l'école")
}{
	{"en", []string{"possessive_english", "porter2"}, nil},
	{"fr", []string{"french"}, []string{"l", "m", "t", "qu", "n", "s", "j", "d", "c", "jusqu", "quoiqu", "lorsqu", "puisqu"}},
	{"es", []string{"spanish"}, nil},
	{"de", []string{"german"}, nil},
	{"it", []string{"italian"}, []string{"c", "l", "all", "dall", "dell", "nell", "sull", "coll", "pell", "gl", "agl", "dagl", "degl", "negl", "sugl", "un", "m", "t", "s", "v", "d"}},
	{"ru", []string{"russian"}, nil},
}

// addContent adds the filters and analyzers of the content to those of the
// files index, and returns the fields of the content: content.<code> stemmed,
// with its words as written in content.<code>.exact, and content.und. The
// filters run in this order: lowercase, elision, stemmers, asciifolding, so
// "ecole" finds "école".
func addContent(filters, analyzers map[string]any) map[string]any {
	analyzer := func(chain ...string) map[string]any {
		return map[string]any{
			"type":        "custom",
			"char_filter": []string{"filename_fold"},
			"tokenizer":   "standard",
			"filter":      slices.Concat([]string{"greek_lowercase"}, chain, []string{"asciifolding"}),
		}
	}
	elision := func(articles []string) map[string]any {
		return map[string]any{"type": "elision", "articles_case": true, "articles": articles}
	}
	// The offsets let the highlighter find the matches without analyzing the text again
	fields := map[string]any{"und": map[string]any{"type": "text", "analyzer": "content_exact", "index_options": "offsets"}}
	var articles []string
	for _, lang := range contentLangs {
		var chain []string
		if lang.articles != nil {
			filters["elision_"+lang.code] = elision(lang.articles)
			chain = append(chain, "elision_"+lang.code)
			articles = append(articles, lang.articles...)
		}
		for _, stemmer := range lang.stemmers {
			filters["stem_"+stemmer] = map[string]any{"type": "stemmer", "language": stemmer}
			chain = append(chain, "stem_"+stemmer)
		}
		analyzers["content_"+lang.code] = analyzer(chain...)
		fields[lang.code] = map[string]any{
			"type": "text", "analyzer": "content_" + lang.code, "index_options": "offsets",
			"fields": map[string]any{"exact": map[string]any{"type": "text", "analyzer": "content_exact"}},
		}
	}
	// The words as written need the elision too: "école" finds "l'école"
	filters["elision_all"] = elision(articles)
	analyzers["content_exact"] = analyzer("elision_all")
	return fields
}

// filesIndexBody returns the definition of the files_v1 index (ADR 008, and
// the content of ADR 015), with its number of primary shards. The n-gram
// analyzer is also used at search time, so that words longer than the grams
// can match. An existing index keeps its definition: cozy-stack search
// rebuild recreates it with this one.
func filesIndexBody(shards int) map[string]any {
	filters := map[string]any{
		"greek_lowercase": map[string]any{"type": "lowercase", "language": "greek"},
	}
	analyzers := map[string]any{
		"filename_index": map[string]any{
			"type":        "custom",
			"char_filter": []string{"filename_fold"},
			"tokenizer":   "filename_ngram",
			"filter":      []string{"greek_lowercase", "asciifolding"},
		},
		"filename_prefix": map[string]any{
			"type":        "custom",
			"char_filter": []string{"filename_fold"},
			"tokenizer":   "standard",
			"filter":      []string{"greek_lowercase", "asciifolding"},
		},
	}
	content := addContent(filters, analyzers)
	return map[string]any{
		"settings": map[string]any{
			"number_of_shards":     shards,
			"auto_expand_replicas": "0-1",
			"analysis": map[string]any{
				"char_filter": map[string]any{
					"filename_fold": map[string]any{"type": "mapping", "mappings": filenameFold},
				},
				"filter": filters,
				"normalizer": map[string]any{
					"LowercaseAscii": map[string]any{
						"type":        "custom",
						"char_filter": []string{"filename_fold"},
						"filter":      []string{"greek_lowercase", "asciifolding"},
					},
				},
				"tokenizer": map[string]any{
					"filename_ngram": map[string]any{
						"type":        "ngram",
						"min_gram":    3,
						"max_gram":    4,
						"token_chars": []string{"letter", "digit"},
					},
				},
				"analyzer": analyzers,
			},
		},
		"mappings": map[string]any{
			"dynamic": "strict",
			"properties": map[string]any{
				"resource_key":      keyword,
				"owner_instance_id": keyword,
				"owner_uid":         keyword,
				"doc_id":            keyword,
				"dir_id":            keyword,
				"scoped_dir_key":    keyword,
				"type":              keyword,
				"name": map[string]any{
					"type":     "text",
					"analyzer": "filename_index",
					"fields": map[string]any{
						"prefix": map[string]any{"type": "search_as_you_type", "analyzer": "filename_prefix"},
						"exact":  map[string]any{"type": "keyword", "normalizer": "LowercaseAscii"},
					},
				},
				"display_name": map[string]any{"type": "keyword", "index": false, "doc_values": false},
				"mime":         keyword,
				"class":        keyword,
				"updated_at":   map[string]any{"type": "date"},
				"trashed":      map[string]any{"type": "boolean"},
				// Written by the content job of ADR 015: empty until then
				"lang":        keyword,
				"content_md5": map[string]any{"type": "keyword", "index": false, "doc_values": false},
				"content":     map[string]any{"properties": content},
			},
		},
	}
}

// scopesIndexBody is the definition of the share_scopes_v1 index. The scope
// docs are never searched by their folder keys, so those keys are only kept
// in _source.
var scopesIndexBody = map[string]any{
	"settings": map[string]any{
		"number_of_shards":     1,
		"auto_expand_replicas": "0-all",
	},
	"mappings": map[string]any{
		"dynamic": "strict",
		"properties": map[string]any{
			"sharing_id":               keyword,
			"owner_instance_id":        keyword,
			"root_dir_id":              keyword,
			"root_file_id":             keyword,
			"active_member_principals": keyword,
			"read_only_principals":     map[string]any{"type": "keyword", "index": false, "doc_values": false},
			"subtree_dir_keys":         map[string]any{"type": "keyword", "index": false, "doc_values": false},
		},
	},
}

var keyword = map[string]any{"type": "keyword"}

// indexBodies returns the definition of each search index.
func indexBodies(client *opensearch.Client) map[string]any {
	return map[string]any{FilesIndex: filesIndexBody(client.Shards()), ScopesIndex: scopesIndexBody}
}

// EnsureIndices creates the search indices that are missing.
func EnsureIndices(ctx context.Context, client *opensearch.Client) error {
	for name, body := range indexBodies(client) {
		err := client.CreateIndex(ctx, name, body)
		if alreadyExists(err) {
			if name == FilesIndex {
				warnShards(ctx, client)
			}
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// alreadyExists tells if a create failed because the index exists.
func alreadyExists(err error) bool {
	var osErr *opensearch.Error
	return errors.As(err, &osErr) && osErr.Status == http.StatusBadRequest &&
		osErr.Type == "resource_already_exists_exception"
}

// warnShards logs when the files index has other shards than the config: they
// are set when the index is created, and changing them needs a reindex.
func warnShards(ctx context.Context, client *opensearch.Client) {
	log := logger.WithNamespace("search")
	shards, err := client.IndexShards(ctx, FilesIndex)
	if err != nil {
		log.Warnf("Could not read the shards of the files index: %s", err)
		return
	}
	if shards != client.Shards() {
		log.Warnf("The files index has %d primary shards, not the %d of the config: an existing index keeps its shards",
			shards, client.Shards())
	}
}
