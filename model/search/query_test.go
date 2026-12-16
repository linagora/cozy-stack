package search

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/cozy/cozy-stack/pkg/opensearch"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/text/unicode/norm"
)

func TestBuildQuery(t *testing.T) {
	body := buildQuery("bob-uid", "report", false, []string{"alice.example.net:d1"}, nil, 20, nil)
	data, err := json.Marshal(body)
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"size": 20,
		"_source": {"excludes": ["content", "content_md5", "lang"]},
		"query": {"bool": {
			"must": [{"bool": {"should": [
				{"match": {"name": {"query": "report", "minimum_should_match": "75%"}}},
				{"multi_match": {"query": "report", "type": "bool_prefix",
					"fields": ["name.prefix", "name.prefix._2gram", "name.prefix._3gram"]}},
				{"match": {"name.exact": {"query": "report", "boost": 4}}}
			], "minimum_should_match": 1}}],
			"filter": [{"bool": {"should": [
				{"term": {"owner_uid": "bob-uid"}},
				{"terms": {"scoped_dir_key": ["alice.example.net:d1"]}}
			], "minimum_should_match": 1}}],
			"must_not": [{"term": {"trashed": true}}]
		}},
		"sort": [{"_score": "desc"}, {"resource_key": "asc"}]
	}`, string(data))

	t.Run("folder keys are sent in chunks", func(t *testing.T) {
		termsChunkSize = 2
		t.Cleanup(func() { termsChunkSize = 65536 })
		body := buildQuery("bob-uid", "x", false, []string{"k1", "k2", "k3"}, nil, 20, nil)
		filter := body["query"].(map[string]any)["bool"].(map[string]any)["filter"].([]any)
		visible := filter[0].(map[string]any)["bool"].(map[string]any)["should"].([]any)
		require.Len(t, visible, 3)
		assert.Equal(t, []string{"k1", "k2"}, visible[1].(map[string]any)["terms"].(map[string]any)["scoped_dir_key"])
		assert.Equal(t, []string{"k3"}, visible[2].(map[string]any)["terms"].(map[string]any)["scoped_dir_key"])
	})

	t.Run("files of single-file drives", func(t *testing.T) {
		body := buildQuery("bob-uid", "x", false, nil, []string{"alice.example.net:f1"}, 20, nil)
		filter := body["query"].(map[string]any)["bool"].(map[string]any)["filter"].([]any)
		visible := filter[0].(map[string]any)["bool"].(map[string]any)["should"].([]any)
		require.Len(t, visible, 2)
		assert.Equal(t, map[string]any{"terms": map[string]any{"resource_key": []string{"alice.example.net:f1"}}}, visible[1])
	})

	t.Run("only own files without drives", func(t *testing.T) {
		body := buildQuery("bob-uid", "x", false, nil, nil, 20, nil)
		filter := body["query"].(map[string]any)["bool"].(map[string]any)["filter"].([]any)
		assert.Len(t, filter[0].(map[string]any)["bool"].(map[string]any)["should"], 1)
	})

	t.Run("next page", func(t *testing.T) {
		body := buildQuery("bob-uid", "x", false, nil, nil, 20, []any{1.5, "bob.example.net:f1"})
		assert.Equal(t, []any{1.5, "bob.example.net:f1"}, body["search_after"])
	})
}

func TestBuildQueryWithContent(t *testing.T) {
	clauses := func(body map[string]any) []any {
		must := body["query"].(map[string]any)["bool"].(map[string]any)["must"].([]any)
		return must[0].(map[string]any)["bool"].(map[string]any)["should"].([]any)
	}
	body := buildQuery("bob-uid", "sales rep", true, nil, nil, 20, nil)
	data, err := json.Marshal(clauses(body)[3:])
	require.NoError(t, err)
	stemmed := `["content.en", "content.fr", "content.es", "content.de", "content.it", "content.ru", "content.und"]`
	exact := `["content.en.exact", "content.fr.exact", "content.es.exact", "content.de.exact", "content.it.exact", "content.ru.exact", "content.und"]`
	assert.JSONEq(t, `[
		{"multi_match": {"query": "sales rep", "operator": "and", "fields": `+stemmed+`, "_name": "content"}},
		{"multi_match": {"query": "sales rep", "type": "phrase", "boost": 2, "fields": `+stemmed+`, "_name": "content"}},
		{"multi_match": {"query": "sales rep", "operator": "and", "type": "bool_prefix", "fields": `+exact+`, "_name": "content"}}
	]`, string(data))
	data, err = json.Marshal(body["highlight"])
	require.NoError(t, err)
	assert.JSONEq(t, `{"pre_tags": ["\ue000"], "post_tags": ["\ue001"], "number_of_fragments": 1,
		"fragment_size": 150, "max_analyzer_offset": 999999, "fields": {"content.*": {}}}`, string(data))

	// The analyzers cut l'a, 2024-1 and R&D: their last terms are short
	for _, q := range []string{"sales re", "l'a", "facture d'a", "2024-1", "R&D", "東京"} {
		assert.Len(t, clauses(buildQuery("bob-uid", q, true, nil, nil, 20, nil)), 5, "no prefix clause for %q", q)
	}
	assert.Len(t, clauses(buildQuery("bob-uid", "l'atelier", true, nil, nil, 20, nil)), 6)
	off := buildQuery("bob-uid", "sales rep", false, nil, nil, 20, nil)
	assert.Len(t, clauses(off), 3)
	assert.NotContains(t, off, "highlight")
}

func TestContentTerms(t *testing.T) {
	kept, last := contentTerms("Sales, re")
	assert.Equal(t, "Sales, re", kept)
	assert.Equal(t, "re", last)
	_, last = contentTerms("abc東")
	assert.Equal(t, "東", last, "an ideograph is a term alone")

	words := make([]string, 40)
	for i := range words {
		words[i] = fmt.Sprintf("w%d", i)
	}
	kept, last = contentTerms(strings.Join(words, " "))
	assert.Equal(t, strings.Join(words[:maxContentTerms], " "), kept)
	assert.Equal(t, words[maxContentTerms-1], last)
	kept, _ = contentTerms(strings.Repeat("東", 40))
	assert.Equal(t, strings.Repeat("東", maxContentTerms), kept)
}

func TestNewHighlight(t *testing.T) {
	h := newHighlight("Sales \ue000and\ue001 😀 \ue000purchases\ue001.")
	assert.Equal(t, Highlight{Field: "content", Text: "Sales and 😀 purchases.", Ranges: [][2]int{{6, 3}, {13, 9}}}, h,
		"the emoji counts 2 UTF-16 units")
	assert.Equal(t, "élan", newHighlight("\ue000élan").Text, "an unclosed mark is dropped")
	assert.Empty(t, newHighlight("\ue000élan").Ranges)

	assert.Nil(t, contentHighlights(nil))
	got := contentHighlights(map[string][]string{
		"content.und":      {"\ue000raw\ue001"},
		"content.fr.exact": {"\ue000exact\ue001"},
		"content.fr":       {"\ue000stem\ue001", "second"},
	})
	assert.Equal(t, []Highlight{{Field: "content", Text: "stem", Ranges: [][2]int{{0, 4}}}}, got, "the stemmed one on a tie")
	got = contentHighlights(map[string][]string{
		"content.en":       {"\ue000invoices\ue001 and purchases"},
		"content.en.exact": {"\ue000invoices\ue001 and \ue000purchases\ue001"},
	})
	assert.Equal(t, [][2]int{{0, 8}, {13, 9}}, got[0].Ranges, "the one that marks the most words")

	t.Run("a long run without a word boundary is clipped", func(t *testing.T) {
		run := strings.Repeat("x", 20_000)
		h := newHighlight(run + " \ue000receipts\ue001 " + run)
		assert.Len(t, h.Text, maxSnippetUnits)
		require.Len(t, h.Ranges, 1)
		assert.Equal(t, "receipts", h.Text[h.Ranges[0][0]:h.Ranges[0][0]+h.Ranges[0][1]])
		assert.Equal(t, snippetSize/2, h.Ranges[0][0], "the match is near the start")

		h = newHighlight(strings.Repeat("😀", 200) + "\ue000a\ue001")
		assert.Equal(t, maxSnippetUnits-1, len(utf16.Encode([]rune(h.Text))), "a pair is not cut")
		assert.NotContains(t, h.Text, "\ufffd")
		assert.Equal(t, [][2]int{{maxSnippetUnits - 2, 1}}, h.Ranges)
	})
}

func TestCursor(t *testing.T) {
	binding := cursorBinding("bob.example.net", "report", false)
	cursor, err := encodeCursor([]any{2.25, "alice.example.net:f1"}, binding)
	require.NoError(t, err)
	after, err := decodeCursor(cursor, binding)
	require.NoError(t, err)
	assert.Equal(t, []any{2.25, "alice.example.net:f1"}, after)

	after, err = decodeCursor("", binding)
	require.NoError(t, err)
	assert.Nil(t, after)

	for _, other := range []string{cursorBinding("bob.example.net", "budget", false), cursorBinding("carol.example.net", "report", false), cursorBinding("bob.example.net", "report", true)} {
		_, err := decodeCursor(cursor, other)
		assert.ErrorIs(t, err, ErrInvalidCursor, "a cursor is for the same caller and query")
	}
	for _, bad := range []string{"%%%", "bm90IGpzb24", "WzEsMiwzXQ", "WyJhIiwiYiJd"} {
		_, err := decodeCursor(bad, binding)
		assert.ErrorIs(t, err, ErrInvalidCursor, bad)
	}
}

func TestCompareScopes(t *testing.T) {
	outer := ScopeDocument{SharingID: "s1", SubtreeDirKeys: []string{"a:root", "a:sub"}}
	inner := ScopeDocument{SharingID: "s0", SubtreeDirKeys: []string{"a:sub"}}
	assert.Negative(t, compareScopes("bob.example.net", outer, inner), "the outermost drive first")
	outer.ReadOnlyPrincipals = []string{"bob.example.net"}
	assert.Positive(t, compareScopes("bob.example.net", outer, inner), "a drive where bob can write first")
	assert.Negative(t, compareScopes("carol.example.net", outer, inner), "only bob is read-only")
}

func TestMemberScopes(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	var path, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		path, body = r.URL.Path, string(data)
		_, _ = fmt.Fprintf(w, `{"docs":[
			{"_id":"s0","found":true,"_source":{"sharing_id":"s0","owner_instance_id":"alice.example.net","root_dir_id":"sub1",
				"active_member_principals":["%[1]s"],"subtree_dir_keys":["alice.example.net:sub1"]}},
			{"_id":"s1","found":true,"_source":{"sharing_id":"s1","owner_instance_id":"alice.example.net","root_dir_id":"root1",
				"active_member_principals":["dave.example.net","%[1]s"],
				"subtree_dir_keys":["alice.example.net:root1","alice.example.net:sub1"]}},
			{"_id":"s2","found":true,"_source":{"sharing_id":"s2","owner_instance_id":"carol.example.net","root_dir_id":"root2",
				"active_member_principals":["dave.example.net"],"subtree_dir_keys":["carol.example.net:root2"]}},
			{"_id":"s3","found":true,"_source":{"sharing_id":"s3","owner_instance_id":"alice.example.net","root_dir_id":"",
				"root_file_id":"file3","active_member_principals":["%[1]s"],"subtree_dir_keys":null}},
			{"_id":"s4","found":false},
			{"_id":"s8","found":true,"_source":{"sharing_id":"s8","owner_instance_id":"alice.example.net","root_dir_id":"",
				"root_file_id":"file3","active_member_principals":["%[1]s"],"read_only_principals":["%[1]s"]}}]}`, inst.Domain)
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	require.NoError(t, err)
	client := opensearch.NewClient(opensearch.Options{URLs: []*url.URL{u}})
	ctx := context.Background()

	t.Run("no drive", func(t *testing.T) {
		dirKeys, fileKeys, drives, err := memberScopes(ctx, client, inst)
		require.NoError(t, err)
		assert.Empty(t, dirKeys)
		assert.Empty(t, fileKeys)
		assert.Empty(t, drives)
		assert.Empty(t, path, "no request to OpenSearch")
	})

	t.Run("drives held and listing the caller", func(t *testing.T) {
		// Every sharing of the caller is looked up: only an active drive has a
		// scope doc, and it lists the caller only if the caller accepted it.
		// The copies are not read: the inactive s0 counts as held.
		for _, s := range []*sharing.Sharing{
			{SID: "s0", Drive: true},
			{SID: "s1", Drive: true, Active: true},
			{SID: "s2", Drive: true, Active: true},
			{SID: "s3", Drive: true, Active: true},
			{SID: "s4", Drive: true, Active: true},
			{SID: "s5", Active: true},
			{SID: "s8", Drive: true, Active: true},
		} {
			require.NoError(t, couchdb.CreateNamedDoc(inst, s))
		}
		dirKeys, fileKeys, drives, err := memberScopes(ctx, client, inst)
		require.NoError(t, err)
		assert.Equal(t, "/share_scopes_v1/_mget", path)
		var sent struct{ IDs []string }
		require.NoError(t, json.Unmarshal([]byte(body), &sent))
		assert.ElementsMatch(t, []string{"s0", "s1", "s2", "s3", "s4", "s5", "s8"}, sent.IDs)
		// s2 does not list the caller, s4 and s5 have no scope doc
		assert.Equal(t, map[string]string{
			"alice.example.net:root1": "s1",
			"alice.example.net:sub1":  "s1", // in the outermost drive
		}, dirKeys)
		assert.Equal(t, map[string]string{"alice.example.net:file3": "s3"}, fileKeys, "the drive where the caller can write")
		assert.Equal(t, map[string]Drive{
			"s0": {OwnerInstanceID: "alice.example.net", RootDirID: "sub1"},
			"s1": {OwnerInstanceID: "alice.example.net", RootDirID: "root1"},
			"s3": {OwnerInstanceID: "alice.example.net", RootFileID: "file3"},
			"s8": {OwnerInstanceID: "alice.example.net", RootFileID: "file3", ReadOnly: true},
		}, drives)
	})
}

func TestSearchWithOpenSearch(t *testing.T) {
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
	owner := testutils.NewSetup(t, t.Name()+"_owner").GetTestInstance()
	caller := testutils.NewSetup(t, t.Name()+"_caller").GetTestInstance()
	client := config.GetConfig().Search
	ctx := context.Background()
	require.NoError(t, EnsureIndices(ctx, client))

	// Files of the caller
	own := createTextFile(t, caller, consts.RootDirID, "budget report.txt")
	createTextFile(t, caller, consts.RootDirID, "invoice invoice")
	createTextFile(t, caller, consts.RootDirID, "invoice")
	trashed := createTextFile(t, caller, consts.RootDirID, "old report.txt")
	_, err := vfs.TrashFile(caller.VFS(), trashed)
	require.NoError(t, err)

	// A drive of the owner where the caller is a member, and one where not
	member := sharing.Member{Status: sharing.MemberStatusReady, Instance: "https://" + caller.Domain}
	// Read-only: its scope doc has read_only_principals, which the mapping accepts
	stranger := sharing.Member{Status: sharing.MemberStatusReady, Instance: "https://stranger.example.net", ReadOnly: true}
	shared := createDrive(t, owner, caller, "drive-member", "/Team", member, "Sub")
	inDrive := createTextFile(t, owner, shared.ID(), "team report.txt")
	sub, err := owner.VFS().DirByPath("/Team/Sub")
	require.NoError(t, err)
	inSub := createTextFile(t, owner, sub.ID(), "agenda.txt")
	other := createDrive(t, owner, caller, "drive-stranger", "/Other", stranger)
	secret := createTextFile(t, owner, other.ID(), "secret report.txt")
	// The owner lists the caller, but the caller does not hold the drive: a
	// member took the address of the caller
	claimed := createDrive(t, owner, caller, "drive-claimed", "/Claimed", member)
	createTextFile(t, owner, claimed.ID(), "claimed report.txt")
	claimedCopy, err := sharing.FindSharing(caller, "drive-claimed")
	require.NoError(t, err)
	require.NoError(t, couchdb.DeleteDoc(caller, claimedCopy))
	private := createTextFile(t, owner, consts.RootDirID, "private report.txt")

	log := logger.WithNamespace("search-test")
	require.NoError(t, Index(ctx, owner, log))
	require.NoError(t, Index(ctx, caller, log))
	// A doc left by a destroyed instance that had the domain of the caller
	leftover := couchdb.Change{DocID: "leftover", Doc: couchdb.JSONDoc{M: map[string]any{
		"_id": "leftover", "type": "file", "name": "leftover report.txt", "dir_id": consts.RootDirID}}}
	require.NoError(t, client.Bulk(ctx, FilesIndex, bulkActions(caller.Domain, "previous-instance", nil, false, []couchdb.Change{leftover}, nil)))
	require.Eventually(t, func() bool {
		var res struct {
			Hits struct {
				Hits []any `json:"hits"`
			} `json:"hits"`
		}
		query := map[string]any{"query": map[string]any{"term": map[string]any{"owner_uid": "previous-instance"}}}
		return client.Search(ctx, FilesIndex, query, &res) == nil && len(res.Hits.Hits) == 1
	}, 5*time.Second, 200*time.Millisecond, "the leftover is searchable")

	names := func(res *Results) map[string]SearchHit {
		out := make(map[string]SearchHit)
		for _, h := range res.Hits {
			out[h.Name] = h
		}
		return out
	}
	var res *Results
	require.Eventually(t, func() bool {
		res, err = Search(ctx, client, caller, "report", 0, "")
		return err == nil && len(res.Hits) == 2
	}, 5*time.Second, 200*time.Millisecond)
	found := names(res)
	require.Contains(t, found, "budget report.txt")
	require.Contains(t, found, "team report.txt")
	assert.NotContains(t, found, "leftover report.txt")
	assert.Equal(t, SearchHit{
		Hit:  Hit{OwnerInstanceID: caller.Domain, DocID: own.ID(), DirID: consts.RootDirID},
		Type: "file", Name: "budget report.txt", Mime: "text/plain", Class: "text",
		UpdatedAt: found["budget report.txt"].UpdatedAt,
	}, found["budget report.txt"])
	assert.Equal(t, "drive-member", found["team report.txt"].DriveID)
	assert.Equal(t, inDrive.ID(), found["team report.txt"].DocID)
	assert.Empty(t, res.Cursor, "a single page")
	assert.Contains(t, res.Drives, "drive-member")
	assert.NotContains(t, res.Drives, "drive-stranger")

	t.Run("the text of the files", func(t *testing.T) {
		const text = "Sales and purchases usually have invoices or receipts."
		// As the content job writes it, also on files that the caller cannot see
		var update strings.Builder
		for _, key := range []string{Key(caller.Domain, own.ID()), Key(owner.Domain, secret.ID()), Key(owner.Domain, private.ID())} {
			fmt.Fprintf(&update, `{"update":{"_id":%q}}`+"\n"+`{"doc":{"lang":"en","content":{"en":%q}}}`+"\n", key, text)
		}
		require.NoError(t, client.Bulk(ctx, FilesIndex, []byte(update.String())))
		caller.FeatureFlags = map[string]any{contentFlag: true}
		t.Cleanup(func() { caller.FeatureFlags = nil })
		search := func(q string) []SearchHit {
			res, err := Search(ctx, client, caller, q, 0, "")
			require.NoError(t, err)
			return res.Hits
		}
		require.Eventually(t, func() bool { return len(search("receipt")) > 0 }, 5*time.Second, 200*time.Millisecond)

		hits := search("receipt")
		require.Len(t, hits, 1, "the plural matches the singular, and the other files are not visible")
		assert.Equal(t, own.ID(), hits[0].DocID)
		assert.Equal(t, []Highlight{{Field: "content", Text: text, Ranges: [][2]int{{45, 8}}}}, hits[0].Highlights)

		hits = search("invoices purch")
		require.Len(t, hits, 1, "the word being typed")
		assert.Equal(t, [][2]int{{10, 9}, {33, 8}}, hits[0].Highlights[0].Ranges)

		hits = search("budget invoices")
		require.Len(t, hits, 1)
		assert.Empty(t, hits[0].Highlights, "a match on the name only has no snippet")

		// A query of 255 characters, with as many clauses as one can have
		words := make([]string, 64)
		for i := range words {
			words[i] = fmt.Sprintf("w%02d", i)
		}
		search(strings.Join(words, " "))

		caller.FeatureFlags = nil
		assert.Empty(t, search("receipt"), "the flag is off")
	})

	t.Run("pages", func(t *testing.T) {
		first, err := Search(ctx, client, caller, "report", 1, "")
		require.NoError(t, err)
		require.Len(t, first.Hits, 1)
		require.NotEmpty(t, first.Cursor)
		second, err := Search(ctx, client, caller, "report", 1, first.Cursor)
		require.NoError(t, err)
		require.Len(t, second.Hits, 1)
		assert.NotEqual(t, first.Hits[0].DocID, second.Hits[0].DocID)
		assert.Empty(t, second.Cursor, "the last page, even if full")
	})

	t.Run("a file in a subfolder of a drive", func(t *testing.T) {
		res, err := Search(ctx, client, caller, "agenda", 0, "")
		require.NoError(t, err)
		require.Len(t, res.Hits, 1)
		assert.Equal(t, inSub.ID(), res.Hits[0].DocID)
		assert.Equal(t, "drive-member", res.Hits[0].DriveID)
	})

	t.Run("prefix of a word being typed", func(t *testing.T) {
		res, err := Search(ctx, client, caller, "budg", 0, "")
		require.NoError(t, err)
		require.Len(t, res.Hits, 1)
		assert.Equal(t, "budget report.txt", res.Hits[0].Name)

		// Two letters give no n-gram: only the prefix clause matches them
		res, err = Search(ctx, client, caller, "bu", 0, "")
		require.NoError(t, err)
		require.Len(t, res.Hits, 1)
		assert.Equal(t, "budget report.txt", res.Hits[0].Name)
	})

	t.Run("substring inside a word", func(t *testing.T) {
		// Not a prefix: only the n-gram clause matches it
		res, err := Search(ctx, client, caller, "udge", 0, "")
		require.NoError(t, err)
		require.Len(t, res.Hits, 1)
		assert.Equal(t, "budget report.txt", res.Hits[0].Name)
	})

	t.Run("the whole name comes first", func(t *testing.T) {
		// Without the clause on the whole name, the name with the word twice
		// would come first
		res, err := Search(ctx, client, caller, "invoice", 0, "")
		require.NoError(t, err)
		require.Len(t, res.Hits, 2)
		assert.Equal(t, "invoice", res.Hits[0].Name)
	})

	t.Run("accents and other scripts", func(t *testing.T) {
		// Names stored decomposed (NFD), as macOS often writes them
		chaine := norm.NFD.String("Chaîne de valeur.txt")
		journal := norm.NFD.String("Ημερολόγιο ταξιδιού.txt")
		newFile := norm.NFD.String("Новый файл.txt")
		minutes := norm.NFD.String("회의록.txt")
		saida := norm.NFD.String("Saïda.txt")
		for _, name := range []string{
			"Отчёт за квартал.pdf", "Straße Plan.txt", "Ελληνικές σημειώσεις.txt",
			"会议记录.docx", "تقرير سنوي.pdf", "Çalışma raporu.txt", "naïve café.txt",
			"Ærøskøbing kort.png", chaine, journal, newFile, minutes, saida,
		} {
			createTextFile(t, caller, consts.RootDirID, name)
		}
		require.NoError(t, Index(ctx, caller, log))
		for q, expected := range map[string]string{
			"отчет":       "Отчёт за квартал.pdf",
			"квартал":     "Отчёт за квартал.pdf",
			"strasse":     "Straße Plan.txt",
			"straße":      "Straße Plan.txt",
			"σημειωσεις":  "Ελληνικές σημειώσεις.txt",
			"会议":          "会议记录.docx",
			"记录":          "会议记录.docx",
			"تقرير":       "تقرير سنوي.pdf",
			"calisma":     "Çalışma raporu.txt",
			"cafe":        "naïve café.txt",
			"aeroskobing": "Ærøskøbing kort.png",
			"ae":          "Ærøskøbing kort.png",
			"chaine":      chaine,
			"chaîne":      chaine,
			"ημερολογιο":  journal,
			"файл":        newFile,
			"회의록":         minutes,
			"saida":       saida,
			// A query pasted decomposed: Hangul jamo never match the syllables
			norm.NFD.String("회의록"): minutes,
		} {
			var res *Results
			require.Eventually(t, func() bool {
				res, err = Search(ctx, client, caller, q, 0, "")
				return err == nil && len(res.Hits) > 0
			}, 5*time.Second, 200*time.Millisecond, q)
			require.Len(t, res.Hits, 1, q)
			assert.Equal(t, expected, res.Hits[0].Name, q)
		}
	})

	t.Run("single-file drive", func(t *testing.T) {
		private, err := vfs.Mkdir(owner.VFS(), "/Private", nil)
		require.NoError(t, err)
		file := createTextFile(t, owner, private.ID(), "minutes.txt")
		createTextFile(t, owner, private.ID(), "minutes draft.txt") // not shared
		members := []sharing.Member{{Status: sharing.MemberStatusOwner, Instance: "https://" + owner.Domain}, member}
		rules := []sharing.Rule{{DocType: consts.Files, Values: []string{file.ID()}}}
		s := &sharing.Sharing{SID: "drive-file", Drive: true, Active: true, Owner: true,
			DriveRootType: sharing.DriveRootTypeFile, Rules: rules, Members: members}
		require.NoError(t, couchdb.CreateNamedDoc(owner, s))
		recipientSide := &sharing.Sharing{SID: "drive-file", Drive: true, Active: true,
			DriveRootType: sharing.DriveRootTypeFile, Rules: rules, Members: members}
		require.NoError(t, couchdb.CreateNamedDoc(caller, recipientSide))
		require.NoError(t, Index(ctx, owner, log)) // also writes the scope doc

		var res *Results
		require.Eventually(t, func() bool {
			res, err = Search(ctx, client, caller, "minutes", 0, "")
			return err == nil && len(res.Hits) > 0
		}, 5*time.Second, 200*time.Millisecond)
		require.Len(t, res.Hits, 1)
		assert.Equal(t, file.ID(), res.Hits[0].DocID)
		assert.Equal(t, "drive-file", res.Hits[0].DriveID)
		assert.Equal(t, Drive{OwnerInstanceID: owner.Domain, RootFileID: file.ID()}, res.Drives["drive-file"])
		paths, err := res.VisiblePaths(caller)
		require.NoError(t, err)
		assert.Equal(t, []VisiblePath{{OK: true}}, paths)

		_, err = vfs.TrashFile(owner.VFS(), file)
		require.NoError(t, err)
		require.NoError(t, Index(ctx, owner, log))
		require.Eventually(t, func() bool {
			res, err = Search(ctx, client, caller, "minutes", 0, "")
			return err == nil && len(res.Hits) == 0
		}, 5*time.Second, 200*time.Millisecond)
	})

	t.Run("a file in a folder drive and in a single-file drive", func(t *testing.T) {
		readOnly := sharing.Member{Status: sharing.MemberStatusReady, Instance: "https://" + caller.Domain, ReadOnly: true}
		archive := createDrive(t, owner, caller, "drive-archive", "/Archive", readOnly)
		file := createTextFile(t, owner, archive.ID(), "ledger.txt")
		members := []sharing.Member{{Status: sharing.MemberStatusOwner, Instance: "https://" + owner.Domain}, member}
		rules := []sharing.Rule{{DocType: consts.Files, Values: []string{file.ID()}}}
		s := &sharing.Sharing{SID: "drive-ledger", Drive: true, Active: true, Owner: true,
			DriveRootType: sharing.DriveRootTypeFile, Rules: rules, Members: members}
		require.NoError(t, couchdb.CreateNamedDoc(owner, s))
		require.NoError(t, couchdb.CreateNamedDoc(caller, &sharing.Sharing{SID: "drive-ledger", Drive: true, Active: true,
			DriveRootType: sharing.DriveRootTypeFile, Rules: rules, Members: members}))
		require.NoError(t, Index(ctx, owner, log))

		hitDrive := func(id string) func() bool {
			return func() bool {
				res, err := Search(ctx, client, caller, "ledger", 0, "")
				return err == nil && len(res.Hits) == 1 && res.Hits[0].DriveID == id
			}
		}
		require.Eventually(t, hitDrive("drive-ledger"), 5*time.Second, 200*time.Millisecond, "the drive where the caller can write")

		s.Members[1].ReadOnly = true
		require.NoError(t, couchdb.UpdateDoc(owner, s))
		require.NoError(t, Index(ctx, owner, log))
		require.Eventually(t, hitDrive("drive-archive"), 5*time.Second, 200*time.Millisecond, "the folder drive, with the same rights")
	})

	t.Run("invalid cursor", func(t *testing.T) {
		_, err := Search(ctx, client, caller, "report", 0, "nope")
		assert.ErrorIs(t, err, ErrInvalidCursor)
		first, err := Search(ctx, client, caller, "report", 1, "")
		require.NoError(t, err)
		_, err = Search(ctx, client, caller, "budget", 1, first.Cursor)
		assert.ErrorIs(t, err, ErrInvalidCursor, "a cursor is for its own query")
		_, err = Search(ctx, client, owner, "report", 1, first.Cursor)
		assert.ErrorIs(t, err, ErrInvalidCursor, "and its own caller")
	})
}

// createDrive creates a folder shared as a drive by owner, with the given
// subfolders: the sharing on both sides, and the scope doc.
func createDrive(t *testing.T, owner, recipient *instance.Instance, id, path string, member sharing.Member, subfolders ...string) *vfs.DirDoc {
	t.Helper()
	root, err := vfs.Mkdir(owner.VFS(), path, nil)
	require.NoError(t, err)
	for _, name := range subfolders {
		_, err := vfs.Mkdir(owner.VFS(), path+"/"+name, nil)
		require.NoError(t, err)
	}
	members := []sharing.Member{{Status: sharing.MemberStatusOwner, Instance: "https://" + owner.Domain}, member}
	rules := []sharing.Rule{{DocType: consts.Files, Values: []string{root.ID()}}}
	ownerSide := &sharing.Sharing{SID: id, Drive: true, Active: true, Owner: true, Description: path[1:], Rules: rules, Members: members}
	require.NoError(t, couchdb.CreateNamedDoc(owner, ownerSide))
	recipientSide := &sharing.Sharing{SID: id, Drive: true, Active: true, Description: path[1:], Rules: rules, Members: members}
	require.NoError(t, couchdb.CreateNamedDoc(recipient, recipientSide))
	doc, keep, err := NewScopeDocument(owner, ownerSide)
	require.NoError(t, err)
	require.True(t, keep)
	require.NoError(t, UpsertScope(context.Background(), config.GetConfig().Search, doc))
	return root
}
