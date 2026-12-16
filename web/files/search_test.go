package files

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/search"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/cozy/cozy-stack/pkg/opensearch"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/cozy/cozy-stack/web/errors"
	"github.com/gavv/httpexpect/v2"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

func TestSearchFiles(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	osURL := os.Getenv("COZY_TEST_OPENSEARCH_URL")
	if osURL != "" {
		t.Setenv("COZY_SEARCH_OPENSEARCH_URL", osURL)
		t.Setenv("COZY_SEARCH_OPENSEARCH_INDEX_PREFIX", fmt.Sprintf("test-%d", time.Now().UnixNano()))
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	_, tok := setup.GetTestClient(consts.Files)
	_, contactsTok := setup.GetTestClient(consts.Contacts)
	ts := setup.GetTestServer("/files", Routes)
	ts.Config.Handler.(*echo.Echo).HTTPErrorHandler = errors.ErrorHandler
	t.Cleanup(ts.Close)

	post := func(t *testing.T, token, path string, body map[string]any) *httpexpect.Response {
		e := testutils.CreateTestClient(t, ts.URL)
		path, query, _ := strings.Cut(path, "?")
		return e.POST(path).
			WithQueryString(query).
			WithHeader("Authorization", "Bearer "+token).
			WithHeader("Accept", "application/vnd.api+json").
			WithJSON(body).
			Expect()
	}

	t.Run("q is required and limited", func(t *testing.T) {
		post(t, tok, "/files/search", map[string]any{"q": "   "}).Status(400)
		post(t, tok, "/files/search", map[string]any{}).Status(400)
		post(t, tok, "/files/search", map[string]any{"q": strings.Repeat("é", 257)}).Status(400)
		post(t, tok, "/files/search?page[limit]=0", map[string]any{"q": "report"}).Status(400)
		post(t, tok, "/files/search?page[limit]=ten", map[string]any{"q": "report"}).Status(400)
	})

	t.Run("a permission on the files is required", func(t *testing.T) {
		post(t, contactsTok, "/files/search", map[string]any{"q": "report"}).Status(403)
	})

	t.Run("search not configured", func(t *testing.T) {
		saved := config.GetConfig().Search
		config.GetConfig().Search = nil
		t.Cleanup(func() { config.GetConfig().Search = saved })
		post(t, tok, "/files/search", map[string]any{"q": "report"}).Status(503)
		// 256 characters pass the validation
		post(t, tok, "/files/search", map[string]any{"q": strings.Repeat("é", 256)}).Status(503)
	})

	t.Run("search unavailable", func(t *testing.T) {
		saved := config.GetConfig().Search
		u, err := url.Parse("http://127.0.0.1:1")
		require.NoError(t, err)
		config.GetConfig().Search = opensearch.NewClient(opensearch.Options{URLs: []*url.URL{u}})
		t.Cleanup(func() { config.GetConfig().Search = saved })
		post(t, tok, "/files/search", map[string]any{"q": "report"}).Status(503).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).Object().
			Value("errors").Array().Value(0).Object().HasValue("detail", "search is unavailable")
	})

	if osURL == "" {
		t.Log("COZY_TEST_OPENSEARCH_URL is not set: the search itself is not tested")
		return
	}

	client := config.GetConfig().Search
	ctx := context.Background()
	dir, err := vfs.MkdirAll(inst.VFS(), "/Documents/2026")
	require.NoError(t, err)
	createFile := func(inst *instance.Instance, dirID, name, mime, class string) *vfs.FileDoc {
		doc, err := vfs.NewFileDoc(name, dirID, 5, nil, mime, class, time.Now(), false, false, false, nil)
		require.NoError(t, err)
		f, err := inst.VFS().CreateFile(doc, nil)
		require.NoError(t, err)
		_, err = f.Write([]byte("hello"))
		require.NoError(t, err)
		require.NoError(t, f.Close())
		return doc
	}
	for _, name := range []string{"Quarterly report.pdf", "Annual report.pdf"} {
		createFile(inst, dir.ID(), name, "application/pdf", "pdf")
	}
	require.NoError(t, search.Index(ctx, inst, logger.WithNamespace("search-test")))
	require.Eventually(t, func() bool {
		res, err := search.Search(ctx, client, inst, "report", 0, "")
		return err == nil && len(res.Hits) == 2
	}, 5*time.Second, 200*time.Millisecond)

	t.Run("search", func(t *testing.T) {
		obj := post(t, tok, "/files/search", map[string]any{"q": "quarterly report"}).
			Status(200).JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).Object()
		data := obj.Value("data").Array()
		data.Length().IsEqual(2)
		first := data.Value(0).Object()
		first.HasValue("type", consts.Files)
		attrs := first.Value("attributes").Object()
		attrs.HasValue("name", "Quarterly report.pdf")
		attrs.HasValue("type", "file")
		attrs.HasValue("mime", "application/pdf")
		attrs.HasValue("class", "pdf")
		attrs.HasValue("dir_id", dir.ID())
		attrs.HasValue("path", "/Documents/2026/Quarterly report.pdf")
		attrs.NotContainsKey("driveId")
		attrs.Value("updated_at").String().NotEmpty()
		obj.Value("links").Object().NotContainsKey("next")
	})

	t.Run("pages", func(t *testing.T) {
		obj := post(t, tok, "/files/search?page[limit]=1", map[string]any{"q": "report"}).
			Status(200).JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).Object()
		obj.Value("data").Array().Length().IsEqual(1)
		next := obj.Value("links").Object().Value("next").String().HasPrefix("/files/search?").Raw()
		nextURL, err := url.Parse(next)
		require.NoError(t, err)
		require.Equal(t, "1", nextURL.Query().Get("page[limit]"), "the next page keeps the size")
		firstID := obj.Value("data").Array().Value(0).Object().Value("id").String().Raw()

		// The link gives the size and the cursor: the body only has q
		second := post(t, tok, next, map[string]any{"q": "report"}).
			Status(200).JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).Object()
		second.Value("data").Array().Length().IsEqual(1)
		second.Value("data").Array().Value(0).Object().Value("id").String().NotEqual(firstID)
	})

	t.Run("invalid cursor", func(t *testing.T) {
		post(t, tok, "/files/search?page[cursor]=nope", map[string]any{"q": "report"}).Status(400)
	})

	t.Run("the text of a file, with its snippet in the meta", func(t *testing.T) {
		notes := createFile(inst, dir.ID(), "notes.txt", "text/plain", "text")
		require.NoError(t, search.Index(ctx, inst, logger.WithNamespace("search-test")))
		// As the content job writes it
		update := fmt.Sprintf(`{"update":{"_id":%q}}`+"\n"+`{"doc":{"lang":"en","content":{"en":%q}}}`+"\n",
			search.Key(inst.Domain, notes.ID()), "The café keeps the receipts in a box.")
		require.NoError(t, client.Bulk(ctx, search.FilesIndex, []byte(update)))
		inst.FeatureFlags = map[string]any{"search.content.enabled": true}
		require.NoError(t, instance.Update(inst))
		t.Cleanup(func() {
			inst.FeatureFlags = nil
			require.NoError(t, instance.Update(inst))
		})

		var data *httpexpect.Array
		require.Eventually(t, func() bool {
			data = post(t, tok, "/files/search", map[string]any{"q": "receipt"}).
				Status(200).JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).Object().
				Value("data").Array()
			return len(data.Iter()) == 1
		}, 5*time.Second, 200*time.Millisecond)
		hit := data.Value(0).Object()
		hit.HasValue("id", notes.ID())
		hit.Value("attributes").Object().NotContainsKey("highlights")
		hit.Value("meta").Object().Value("highlights").IsEqual([]any{map[string]any{
			"field": "content", "text": "The café keeps the receipts in a box.", "ranges": []any{[]any{19, 8}},
		}})

		// A match on the name has no snippet
		obj := post(t, tok, "/files/search", map[string]any{"q": "quarterly"}).
			Status(200).JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).Object()
		obj.Value("data").Array().Value(0).Object().Value("meta").Object().NotContainsKey("highlights")
	})

	t.Run("a file whose folder was trashed after indexing is left out", func(t *testing.T) {
		gone, err := vfs.MkdirAll(inst.VFS(), "/Gone")
		require.NoError(t, err)
		createFile(inst, gone.ID(), "zebra.txt", "text/plain", "text")
		require.NoError(t, search.Index(ctx, inst, logger.WithNamespace("search-test")))
		require.Eventually(t, func() bool {
			res, err := search.Search(ctx, client, inst, "zebra", 0, "")
			return err == nil && len(res.Hits) == 1
		}, 5*time.Second, 200*time.Millisecond)

		// Not indexed again: the index still has the file, not in the trash
		_, err = vfs.TrashDir(inst.VFS(), gone)
		require.NoError(t, err)
		post(t, tok, "/files/search", map[string]any{"q": "zebra"}).
			Status(200).JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).Object().
			Value("data").Array().IsEmpty()
	})

	t.Run("the file of a single-file drive", func(t *testing.T) {
		owner := testutils.NewSetup(t, t.Name()).GetTestInstance()
		private, err := vfs.Mkdir(owner.VFS(), "/Private", nil)
		require.NoError(t, err)
		file := createFile(owner, private.ID(), "giraffe.txt", "text/plain", "text")
		s := sharing.Sharing{SID: "drive-giraffe", Drive: true, Active: true, DriveRootType: sharing.DriveRootTypeFile,
			Rules: []sharing.Rule{{DocType: consts.Files, Values: []string{file.ID()}}},
			Members: []sharing.Member{{Status: sharing.MemberStatusOwner, Instance: "https://" + owner.Domain},
				{Status: sharing.MemberStatusReady, Instance: "https://" + inst.Domain}}}
		recipientSide := s
		require.NoError(t, couchdb.CreateNamedDocWithDB(inst, &recipientSide))
		s.Owner = true
		require.NoError(t, couchdb.CreateNamedDocWithDB(owner, &s))
		require.NoError(t, search.Index(ctx, owner, logger.WithNamespace("search-test")))
		require.Eventually(t, func() bool {
			res, err := search.Search(ctx, client, inst, "giraffe", 0, "")
			return err == nil && len(res.Hits) == 1
		}, 5*time.Second, 200*time.Millisecond)

		attrs := post(t, tok, "/files/search", map[string]any{"q": "giraffe"}).
			Status(200).JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).Object().
			Value("data").Array().Value(0).Object().Value("attributes").Object()
		attrs.HasValue("path", "/giraffe.txt")
		attrs.HasValue("driveId", "drive-giraffe")
	})
}
