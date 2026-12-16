package search

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/cozy/cozy-stack/pkg/opensearch"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	frenchText  = "Les factures de l'école sont arrivées ce matin, et nous devons les payer avant la fin du mois."
	englishText = "The invoices of the school arrived this morning, and we have to pay them before the end of the month."
)

func TestDetectLang(t *testing.T) {
	assert.Equal(t, "fr", detectLang(frenchText))
	assert.Equal(t, "en", detectLang(englishText))
	assert.Equal(t, "ru", detectLang("Счета из школы пришли сегодня утром, и мы должны оплатить их до конца месяца."))
	assert.Equal(t, "ru", detectLang("Отчёт о продажах за первый квартал"), "detected as Bulgarian, not reliable")
	assert.Equal(t, "und", detectLang("Рахунки зі школи прийшли сьогодні вранці, і ми повинні сплатити їх до кінця місяця."),
		"Ukrainian is reliable")
	assert.Equal(t, "und", detectLang("Invoice 2026-114"), "too short to tell")
	assert.Equal(t, "und", detectLang("As faturas da escola chegaram esta manhã, e temos de pagá-las antes do fim do mês."),
		"Portuguese has no stemmed field")
	assert.Equal(t, "fr", detectLang(strings.Repeat(frenchText+" ", 200)+strings.Repeat(englishText+" ", 2000)),
		"only the start is read")
}

func TestBulkActionsClearBlockedText(t *testing.T) {
	av := &config.AntivirusContextConfig{Enabled: true, Actions: map[string][]string{"infected": {}}}
	changes := []couchdb.Change{
		{DocID: "f1", Doc: couchdb.JSONDoc{M: map[string]any{"_id": "f1", "type": "file", "name": "a.pdf", "dir_id": "d1",
			"antivirus_scan": map[string]any{"status": "infected"}}}},
		{DocID: "f2", Doc: couchdb.JSONDoc{M: map[string]any{"_id": "f2", "type": "file", "name": "b.pdf", "dir_id": "d1"}}},
	}
	lines := strings.Split(strings.TrimSpace(string(bulkActions(domain, "alice-uid", av, true, changes, nil))), "\n")
	require.Len(t, lines, 6)
	assert.Equal(t, `{"update":{"_id":"alice.example.net:f1","retry_on_conflict":3}}`, lines[2])
	assert.Contains(t, lines[1], `"detect_noop":false`)
	assert.Equal(t, `{"detect_noop":false,"doc":{"content":{"de":null,"en":null,"es":null,"fr":null,"it":null,"ru":null,"und":null},`+
		`"content_md5":null,"lang":null}}`, lines[3])
	assert.Contains(t, lines[4], `"alice.example.net:f2"`, "a clean file keeps its text")

	// Without the flag, the text of every changed file is cleared in its update
	off := strings.Split(strings.TrimSpace(string(bulkActions(domain, "alice-uid", av, false, changes, nil))), "\n")
	require.Len(t, off, 4)
	for _, doc := range []string{off[1], off[3]} {
		assert.NotContains(t, doc, "detect_noop")
		assert.Contains(t, doc, `"content":{"de":null,"en":null,"es":null,"fr":null,"it":null,"ru":null,"und":null},"lang":null,"content_md5":null}`)
	}
}

func TestIndexContent(t *testing.T) {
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
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	client := config.GetConfig().Search
	require.NotNil(t, client)
	deleteTestIndices(t, client)
	ctx := context.Background()
	log := logger.WithNamespace("search-test")

	pushJob = func(*instance.Instance) error { return nil }
	var pushed [][]string
	pushContentJob = func(_ *instance.Instance, ids []string) error { pushed = append(pushed, ids); return nil }
	t.Cleanup(func() { pushJob, pushContentJob = defaultPushJob, defaultPushContentJob })

	file := createFile(t, inst, "facture.txt", "text/plain", frenchText, nil)
	image := createFile(t, inst, "photo.png", "image/png", "not a text", nil)

	t.Run("the flag is off", func(t *testing.T) {
		require.NoError(t, Index(ctx, inst, log))
		assert.Empty(t, pushed)
		require.NoError(t, IndexContent(ctx, inst, []string{file.ID()}, log))
		got := indexed(t, client, inst.Domain, file.ID())[file.ID()]
		assert.Nil(t, got["lang"])
		for lang, text := range got["content"].(map[string]any) {
			assert.Nil(t, text, lang)
		}
	})

	inst.FeatureFlags = map[string]any{contentFlag: true}

	t.Run("a reset pushes the files with a text", func(t *testing.T) {
		require.NoError(t, Reset(ctx, inst))
		require.NoError(t, Index(ctx, inst, log))
		assert.Equal(t, [][]string{{file.ID()}}, pushed, "an image has no text")
	})

	t.Run("the text goes to the field of its language", func(t *testing.T) {
		require.NoError(t, IndexContent(ctx, inst, pushed[0], log))
		got := indexed(t, client, inst.Domain, file.ID())[file.ID()]
		assert.Equal(t, "fr", got["lang"])
		assert.Equal(t, frenchText, got["content"].(map[string]any)["fr"])
		assert.Equal(t, contentMD5(t, inst, file.ID()), got["content_md5"])
	})

	t.Run("a rename pushes nothing", func(t *testing.T) {
		pushed = nil
		file = rename(t, inst, file, "facture-2026.txt")
		require.NoError(t, Index(ctx, inst, log))
		assert.Empty(t, pushed)
		assert.Equal(t, "fr", indexed(t, client, inst.Domain, file.ID())[file.ID()]["lang"])
	})

	t.Run("a new version replaces the text", func(t *testing.T) {
		file = createFile(t, inst, file.DocName, "text/plain", englishText, file)
		require.NoError(t, Index(ctx, inst, log))
		require.Equal(t, [][]string{{file.ID()}}, pushed)
		require.NoError(t, IndexContent(ctx, inst, pushed[0], log))
		got := indexed(t, client, inst.Domain, file.ID())[file.ID()]
		assert.Equal(t, "en", got["lang"])
		content := got["content"].(map[string]any)
		assert.Equal(t, englishText, content["en"])
		assert.Nil(t, content["fr"], "the text of the old version is cleared")
		assert.Equal(t, contentMD5(t, inst, file.ID()), got["content_md5"])
	})

	t.Run("a text is not written over a newer change", func(t *testing.T) {
		key := Key(inst.Domain, file.ID())
		read, err := loadContentVersions(ctx, client, []string{key})
		require.NoError(t, err)
		// No indexed field changes: the doc gets a new version all the same
		tags := []string{"paid"}
		file, err = vfs.ModifyFileMetadata(inst.VFS(), file, &vfs.DocPatch{Tags: &tags})
		require.NoError(t, err)
		require.NoError(t, Index(ctx, inst, log))
		err = writeContent(ctx, client, key, read[key], contentDoc(frenchText, "v1:old"))
		var osErr *opensearch.Error
		require.ErrorAs(t, err, &osErr)
		assert.Equal(t, http.StatusConflict, osErr.Status)
		assert.Equal(t, "en", indexed(t, client, inst.Domain, file.ID())[file.ID()]["lang"])
	})

	t.Run("a text written while the instance is destroyed is cleared", func(t *testing.T) {
		file = createFile(t, inst, file.DocName, "text/plain", frenchText, file)
		require.NoError(t, Index(ctx, inst, log))
		calls := 0
		destroyed = func(*instance.Instance) (bool, error) { calls++; return calls > 1, nil }
		t.Cleanup(func() { destroyed = defaultDestroyed })
		require.NoError(t, IndexContent(ctx, inst, []string{file.ID()}, log))
		assert.Equal(t, 2, calls)
		got := indexed(t, client, inst.Domain, file.ID())[file.ID()]
		assert.Nil(t, got["content"].(map[string]any)["fr"])
		assert.Nil(t, got["content_md5"])
	})

	t.Run("a job stopped with the stack pushes its files again", func(t *testing.T) {
		pushed = nil
		stopped, cancel := context.WithCancel(ctx)
		cancel()
		err := IndexContent(stopped, inst, []string{file.ID(), image.ID()}, log)
		assert.Equal(t, job.ErrAbort, err, "not run again by the worker")
		assert.Equal(t, [][]string{{file.ID(), image.ID()}}, pushed)
	})

	t.Run("the text of a destroyed instance is cleared", func(t *testing.T) {
		require.NoError(t, IndexContent(ctx, inst, []string{file.ID()}, log))
		require.Equal(t, "fr", indexed(t, client, inst.Domain, file.ID())[file.ID()]["lang"])

		// The text is up to date: only the clear at the start of the job removes it
		inst.Deleting = true
		require.NoError(t, instance.Update(inst))
		t.Cleanup(func() { inst.Deleting = false; _ = instance.Update(inst) })
		require.NoError(t, IndexContent(ctx, inst, []string{file.ID(), image.ID()}, log))
		got := indexed(t, client, inst.Domain, file.ID(), image.ID())
		assert.Nil(t, got[file.ID()]["content"].(map[string]any)["fr"])
		assert.Nil(t, got[file.ID()]["content_md5"])
		assert.Contains(t, got, image.ID(), "a doc is not deleted")
	})

	t.Run("a file that the antivirus blocks gets no text", func(t *testing.T) {
		inst.Deleting = false
		require.NoError(t, instance.Update(inst))
		conf := config.GetConfig()
		previous, hadPrevious := conf.Contexts[config.DefaultInstanceContext]
		conf.Contexts[config.DefaultInstanceContext] = map[string]any{
			"antivirus": map[string]any{"enabled": true, "actions": map[string]any{"pending": []any{}}},
		}
		t.Cleanup(func() {
			if hadPrevious {
				conf.Contexts[config.DefaultInstanceContext] = previous
			} else {
				delete(conf.Contexts, config.DefaultInstanceContext)
			}
		})
		// Pending until its scan, which does not run here
		virus := createFile(t, inst, "virus.txt", "text/plain", frenchText, nil)
		require.Equal(t, vfs.AVStatusPending, virus.AntivirusScan.Status)

		pushed = nil
		require.NoError(t, Index(ctx, inst, log))
		assert.Empty(t, pushed)
		// As if it was pushed before its status changed
		require.NoError(t, IndexContent(ctx, inst, []string{virus.ID()}, log))
		got := indexed(t, client, inst.Domain, virus.ID())[virus.ID()]
		assert.Nil(t, got["content"].(map[string]any)["fr"])
		assert.Nil(t, got["content_md5"])
	})
}

var (
	defaultPushContentJob = pushContentJob
	defaultDestroyed      = destroyed
)

// createFile creates a file at the root, or a new version of old.
func createFile(t *testing.T, inst *instance.Instance, name, mime, content string, old *vfs.FileDoc) *vfs.FileDoc {
	t.Helper()
	var doc *vfs.FileDoc
	if old == nil {
		var err error
		doc, err = vfs.NewFileDoc(name, "", int64(len(content)), nil, mime, strings.Split(mime, "/")[0], time.Now(), false, false, false, nil)
		require.NoError(t, err)
	} else {
		doc = old.Clone().(*vfs.FileDoc)
		doc.ByteSize, doc.MD5Sum = int64(len(content)), nil
	}
	f, err := inst.VFS().CreateFile(doc, old)
	require.NoError(t, err)
	_, err = f.Write([]byte(content))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	doc, err = inst.VFS().FileByID(doc.ID())
	require.NoError(t, err)
	return doc
}

func rename(t *testing.T, inst *instance.Instance, file *vfs.FileDoc, name string) *vfs.FileDoc {
	t.Helper()
	renamed, err := vfs.ModifyFileMetadata(inst.VFS(), file, &vfs.DocPatch{Name: &name})
	require.NoError(t, err)
	return renamed
}

func contentMD5(t *testing.T, inst *instance.Instance, id string) string {
	t.Helper()
	doc, err := inst.VFS().FileByID(id)
	require.NoError(t, err)
	return extractorVersion + base64.StdEncoding.EncodeToString(doc.MD5Sum)
}
