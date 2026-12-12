package search

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// failingContent is a file that cannot be read.
type failingContent struct{ err error }

func (f failingContent) Read([]byte) (int, error)          { return 0, f.err }
func (f failingContent) ReadAt([]byte, int64) (int, error) { return 0, f.err }

func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		w, err := zw.Create(name)
		require.NoError(t, err)
		_, err = w.Write([]byte(files[name]))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func extract(t *testing.T, mime string, content []byte) string {
	t.Helper()
	text, err := ExtractText(context.Background(), mime, bytes.NewReader(content), int64(len(content)))
	require.NoError(t, err)
	return text
}

func TestExtractText(t *testing.T) {
	config.UseTestFile(t)

	t.Run("a text file has its spaces collapsed", func(t *testing.T) {
		assert.Equal(t, "Héllo wörld again", extract(t, "text/plain", []byte("  Héllo\n\n wörld \t again ")))
		assert.Equal(t, "a,b c,d", extract(t, "text/csv", []byte("a,b\nc,d\n")))
		assert.Equal(t, `{"a": 1}`, extract(t, "application/json", []byte(`{"a": 1}`)))
	})

	t.Run("the text is composed, without invalid bytes and highlight markers", func(t *testing.T) {
		decomposed := "e" + string(rune(0x301)) + "t" + string(rune(0xE000)) + "e" + string(rune(0xE001)) + "\xff!"
		assert.Equal(t, "éte!", extract(t, "text/plain", []byte(decomposed)))
	})

	t.Run("the text is cut on a character", func(t *testing.T) {
		text := extract(t, "text/plain", []byte(strings.Repeat("é", 600_000)))
		assert.Equal(t, maxTextBytes-1, len(text))
		assert.True(t, utf8.ValidString(text))
	})

	t.Run("html", func(t *testing.T) {
		page := `<html><head><title>Report</title><style>p { color: red }</style><script>var hidden = 1</script></head>
			<body><h1>Title</h1><p>Hello &amp; <b>good</b>bye</p></body></html>`
		assert.Equal(t, "Report Title Hello & goodbye", extract(t, "text/html", []byte(page)))
	})

	t.Run("html excludes noscript while preserving visible literal examples", func(t *testing.T) {
		page := `<p>Visible before</p><noscript><iframe src="https://example.invalid/fallback"></iframe></noscript>` +
			`<p>Visible after</p><xmp><b>literal example</b></xmp>`
		assert.Equal(t, "Visible before Visible after <b>literal example</b>", extract(t, "text/html", []byte(page)))
	})
	t.Run("html excludes hidden raw text and resumes after the end tag", func(t *testing.T) {
		for _, start := range []string{"noscript/", "iframe", "noembed", "noframes"} {
			t.Run(start, func(t *testing.T) {
				end := strings.TrimSuffix(start, "/")
				page := `<p>Before</p><` + start + `>Hidden <a>markup</a></` + end + `><p>After</p>`
				assert.Equal(t, "Before After", extract(t, "text/html", []byte(page)))
			})
		}
	})

	t.Run("office files", func(t *testing.T) {
		odf := `<office:document-content xmlns:office="o" xmlns:text="t" xmlns:table="tb"><office:body>
			<text:h>Title</text:h><text:p>Hello <text:span>wor</text:span>ld</text:p>
			<table:table-cell><text:p>cellA</text:p></table:table-cell><table:table-cell><text:p>cellB</text:p></table:table-cell>
			</office:body></office:document-content>`
		for _, tt := range []struct {
			mime     string
			files    map[string]string
			expected string
		}{
			{mimeDocx, map[string]string{
				"word/document.xml": `<w:document xmlns:w="w"><w:body><w:p><w:r><w:t>Quarterly re</w:t></w:r><w:r><w:t>port</w:t></w:r></w:p>` +
					`<w:tbl><w:tr><w:tc><w:p><w:r><w:t>A1</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>B1</w:t></w:r></w:p></w:tc></w:tr></w:tbl></w:body></w:document>`,
				"word/styles.xml": `<w:styles xmlns:w="w"><w:style>NotIndexed</w:style></w:styles>`,
			}, "Quarterly report A1 B1"},
			{mimeXlsx, map[string]string{
				"xl/sharedStrings.xml":     `<sst xmlns="s"><si><t>Invoice</t></si><si><r><t>Total </t></r><r><t>amount</t></r></si><si><t>Café &amp; thé</t></si></sst>`,
				"xl/worksheets/sheet1.xml": `<worksheet xmlns="s"><sheetData><row><c t="s"><v>0</v></c></row></sheetData></worksheet>`,
			}, "Invoice Total amount Café & thé"},
			{mimePptx, map[string]string{
				"ppt/slides/slide1.xml": `<p:sld xmlns:p="p" xmlns:a="a"><a:p><a:r><a:t>Road</a:t></a:r><a:r><a:t>map</a:t></a:r></a:p><a:p><a:r><a:t>Second bullet</a:t></a:r></a:p></p:sld>`,
			}, "Roadmap Second bullet"},
			{mimeOdt, map[string]string{"content.xml": odf, "styles.xml": `<s>NotIndexed</s>`}, "Title Hello world cellA cellB"},
			{mimeOds, map[string]string{"content.xml": odf}, "Title Hello world cellA cellB"},
			{mimeOdp, map[string]string{"content.xml": odf}, "Title Hello world cellA cellB"},
		} {
			assert.Equal(t, tt.expected, extract(t, tt.mime, zipOf(t, tt.files)), tt.mime)
		}
	})

	t.Run("the entries of a zip are not inflated past the limit of the file", func(t *testing.T) {
		defer func(old int64) { maxInflatedBytes = old }(maxInflatedBytes)
		maxInflatedBytes = 1024
		slide := func(text string) string {
			return `<p:sld xmlns:p="p" xmlns:a="a"><a:p><a:r><a:t>` + text + `</a:t></a:r></a:p>` + strings.Repeat("<a:p></a:p>", 200) + `</p:sld>`
		}
		assert.Equal(t, "first", extract(t, mimePptx, zipOf(t, map[string]string{
			"ppt/slides/slide1.xml": slide("first"), "ppt/slides/slide2.xml": slide("second"),
		})))
	})

	t.Run("deeply nested XML is not followed", func(t *testing.T) {
		doc := `<w:document xmlns:w="w"><w:p><w:r><w:t>before</w:t></w:r></w:p>` + strings.Repeat("<w:x>", maxXMLDepth) + `<w:t>hidden</w:t>`
		assert.Equal(t, "before", extract(t, mimeDocx, zipOf(t, map[string]string{"word/document.xml": doc})))
	})

	t.Run("a file that cannot be parsed has no text", func(t *testing.T) {
		assert.Empty(t, extract(t, mimeDocx, []byte("not a zip")))
		if !testing.Short() {
			assert.Empty(t, extract(t, "application/pdf", []byte("not a pdf")))
		}
	})

	t.Run("pdf", func(t *testing.T) {
		if testing.Short() {
			t.Skip(`this test requires the "gs" binary`)
		}
		content, err := os.ReadFile("../../tests/fixtures/text.pdf")
		require.NoError(t, err)
		assert.Equal(t, "Quarterly report Café invoices 2026", extract(t, "application/pdf", content))
	})

	t.Run("the other files are not read", func(t *testing.T) {
		unread := failingContent{errors.New("must not be read")}
		for _, mime := range []string{"image/png", "application/zip", "application/msword", consts.NoteMimeType} {
			text, err := ExtractText(context.Background(), mime, unread, 10)
			require.NoError(t, err, mime)
			assert.Empty(t, text, mime)
		}
		text, err := ExtractText(context.Background(), "text/plain", unread, maxFileSize+1)
		require.NoError(t, err)
		assert.Empty(t, text)
	})

	t.Run("a read error is returned, to try again later", func(t *testing.T) {
		broken := errors.New("the storage is down")
		for _, mime := range []string{"text/plain", "text/html", mimeDocx} {
			_, err := ExtractText(context.Background(), mime, failingContent{broken}, 10)
			assert.ErrorIs(t, err, broken, mime)
		}
		if !testing.Short() {
			_, err := ExtractText(context.Background(), "application/pdf", failingContent{broken}, 10)
			assert.ErrorIs(t, err, broken)
		}
	})
}
