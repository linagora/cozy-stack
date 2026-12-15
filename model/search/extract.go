package search

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"os/exec"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"unicode/utf8"

	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/pdf"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

const (
	// maxTextBytes is the size of the text kept for a file. The highlighter of
	// OpenSearch fails over 1,000,000 UTF-16 units, and a text never has more
	// units than bytes.
	maxTextBytes = 999_999
	// maxFileSize is the size over which a file is not read: on Swift, ReadAt
	// loads the whole object in memory.
	maxFileSize = 100 << 20
	// maxRawBytes is what is taken from a file before its spaces are collapsed.
	maxRawBytes = 4 << 20
	// Bound the directory work done by zip.NewReader before it returns the entries.
	maxZipDirectoryBytes = 1 << 20
	maxZipEntries        = 4096

	mimeDocx = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	mimeXlsx = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
	mimePptx = "application/vnd.openxmlformats-officedocument.presentationml.presentation"
	mimeOdt  = "application/vnd.oasis.opendocument.text"
	mimeOds  = "application/vnd.oasis.opendocument.spreadsheet"
	mimeOdp  = "application/vnd.oasis.opendocument.presentation"
)

// maxInflatedBytes is what is read from the entries of a zip once inflated,
// for the whole file: a small zip can hold gigabytes of XML (a variable for
// the tests).
var maxInflatedBytes int64 = 64 << 20

// maxXMLDepth is the nesting of the elements over which an XML entry is no
// longer read: the decoder keeps every open element in memory.
const maxXMLDepth = 256

// maxXMLTokenBytes bounds the decoder's allocations for a single text node or tag.
const maxXMLTokenBytes = 1 << 20

// textMimes are the types read as text, with text/*.
var textMimes = []string{
	"application/json", "application/xml", "application/javascript",
	"application/yaml", "application/x-yaml", "application/x-sh",
}

// officeParts gives, for an office file, the prefixes of its zip entries that
// hold the text.
var officeParts = map[string][]string{
	mimeDocx: {"word/document", "word/footnotes", "word/endnotes", "word/header", "word/footer"},
	// The text of the cells: the numbers and the sheet names are left out
	mimeXlsx: {"xl/sharedStrings"},
	mimePptx: {"ppt/slides/slide", "ppt/notesSlides/"},
	mimeOdt:  {"content.xml"},
	mimeOds:  {"content.xml"},
	mimeOdp:  {"content.xml"},
}

// xmlBreaks are the elements of the office formats that end a word:
// paragraphs, headings, cells, line breaks and tabs. A run of text does not,
// as a word can be split in several runs.
var xmlBreaks = []string{"p", "h", "si", "tc", "table-cell", "br", "line-break", "tab"}

// markers removes the two private-use characters that mark the matches in the
// snippets of a search: icon fonts put them in PDF and HTML files.
var markers = strings.NewReplacer(string(rune(0xE000)), "", string(rune(0xE001)), "")

// Content is the content of a file, read in sequence or, for the zip formats,
// at random places.
type Content interface {
	io.Reader
	io.ReaderAt
}

// ExtractText returns the plain text of a file for the content search (ADR
// 015): composed (NFC), with single spaces, and cut at maxTextBytes. A type
// with no extractor, a file over maxFileSize and a file that cannot be parsed
// have no text, as a PDF that Ghostscript cannot read in its time. An error
// means that the file could not be read, or that ctx is done: the extraction
// can be tried again.
//
// A note is not read here: its text comes from its metadata.
func ExtractText(ctx context.Context, mime string, content Content, size int64) (string, error) {
	if size > maxFileSize || mime == consts.NoteMimeType {
		return "", nil
	}
	c := &tracked{Content: content}
	var raw []byte
	var err error
	switch {
	case mime == "text/html":
		raw = htmlText(c)
	case strings.HasPrefix(mime, "text/"), slices.Contains(textMimes, mime):
		input := io.LimitReader(c, maxRawBytes)
		// shortcut: unmarked legacy text can lose accents, add decoding if those encodings are needed.
		decoded := transform.NewReader(input, unicode.BOMOverride(transform.Nop))
		raw, _ = io.ReadAll(io.LimitReader(decoded, maxRawBytes))
	case mime == "application/pdf":
		if err := ctx.Err(); err != nil {
			return "", err
		}
		input := bufio.NewReader(c)
		ok, readErr := skipPDFPreamble(input)
		if readErr != nil {
			return "", readErr
		}
		if !ok {
			break
		}
		raw, err = config.PDF().ExtractText(ctx, input, maxRawBytes)
		var exit *exec.ExitError
		if errors.As(err, &exit) && !pdfInterrupted(exit) || errors.Is(err, pdf.ErrTextTimeout) {
			// Ghostscript cannot read this PDF, or not in its time: a retry,
			// at each change of the file, would not do better
			err = nil
		}
	case officeParts[mime] != nil:
		raw = zipText(ctx, c, size, officeParts[mime])
		err = ctx.Err()
	default:
		return "", nil
	}
	if rerr := c.err.Load(); rerr != nil {
		return "", *rerr
	}
	if err != nil {
		return "", err
	}
	return cleanText(raw), nil
}

// hasText tells if a file of this type can have a text: from ExtractText, or
// from its metadata for a note.
func hasText(mime string) bool {
	return mime == consts.NoteMimeType || mime == "application/pdf" || strings.HasPrefix(mime, "text/") ||
		slices.Contains(textMimes, mime) || officeParts[mime] != nil
}

// skipPDFPreamble leaves Ghostscript positioned at the PDF signature.
func skipPDFPreamble(r *bufio.Reader) (bool, error) {
	header, err := r.Peek(1024)
	if err != nil && err != io.EOF {
		return false, err
	}
	const whitespace = " \t\r\n\f"
	start := bytes.TrimLeft(header, whitespace)
	start = bytes.TrimPrefix(start, []byte("\ufeff"))
	start = bytes.TrimLeft(start, whitespace)
	if !bytes.HasPrefix(start, []byte("%PDF-")) {
		return false, nil
	}
	_, err = r.Discard(len(header) - len(start))
	return true, err
}

func pdfInterrupted(exit *exec.ExitError) bool {
	status, ok := exit.Sys().(syscall.WaitStatus)
	if !ok {
		return false
	}
	switch status.Signal() {
	case syscall.SIGTERM, syscall.SIGINT, syscall.SIGKILL:
		return true
	default:
		return false
	}
}

// tracked keeps the first read error of a content, to tell a file that cannot
// be read now from a file that cannot be parsed. Ghostscript reads it from
// another goroutine.
type tracked struct {
	Content
	err atomic.Pointer[error]
}

func (c *tracked) Read(p []byte) (int, error) {
	n, err := c.Content.Read(p)
	c.keep(err)
	return n, err
}

func (c *tracked) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.Content.ReadAt(p, off)
	c.keep(err)
	return n, err
}

func (c *tracked) keep(err error) {
	if err != nil && err != io.EOF {
		c.err.CompareAndSwap(nil, &err)
	}
}

// cleanText returns a text as it is indexed: valid UTF-8, composed, with
// single spaces, and cut at maxTextBytes on a character.
func cleanText(raw []byte) string {
	text := markers.Replace(strings.ToValidUTF8(string(raw), ""))
	text = strings.Join(strings.Fields(norm.NFC.String(text)), " ")
	if len(text) > maxTextBytes {
		cut := maxTextBytes
		for !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = strings.Clone(text[:cut])
	}
	return text
}

// htmlText returns the text of an HTML page, without scripts, styles, or hidden fallbacks.
func htmlText(r io.Reader) []byte {
	var buf bytes.Buffer
	z := html.NewTokenizer(r)
	// shortcut: the text after a token over this size, like an inline image,
	// is lost; raise it if such pages matter
	z.SetMaxBuf(maxRawBytes)
	skipped := false
	for buf.Len() < maxRawBytes {
		switch tt := z.Next(); tt {
		case html.ErrorToken:
			return buf.Bytes()
		case html.TextToken:
			if !skipped {
				buf.Write(z.Text())
			}
		case html.StartTagToken, html.EndTagToken, html.SelfClosingTagToken:
			name, _ := z.TagName()
			switch atom.Lookup(name) {
			case atom.Script, atom.Style:
				skipped = tt == html.StartTagToken
			case atom.Noscript, atom.Iframe, atom.Noembed, atom.Noframes:
				// The tokenizer can still read raw text after a self-closing tag.
				skipped = tt != html.EndTagToken
			case atom.A, atom.B, atom.I, atom.U, atom.Em, atom.Strong, atom.Span, atom.Sub, atom.Sup,
				atom.Small, atom.Code, atom.Font, atom.Mark:
				// An inline element can be inside a word
			default:
				buf.WriteByte(' ')
			}
		}
	}
	return buf.Bytes()
}

// zipText returns the text nodes of the XML entries of a zip whose name has
// one of the prefixes.
func zipText(ctx context.Context, r io.ReaderAt, size int64, prefixes []string) []byte {
	input := &zipInput{ctx: ctx, src: io.NewSectionReader(r, 0, size), directoryBytesLeft: maxZipDirectoryBytes}
	zr, err := zip.NewReader(input, size)
	if err != nil || len(zr.File) > maxZipEntries {
		return nil
	}
	input.directoryBytesLeft = -1
	var buf bytes.Buffer
	budget := maxInflatedBytes
	for _, f := range zr.File {
		if ctx.Err() != nil || budget <= 0 || buf.Len() >= maxRawBytes {
			break
		}
		if !slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(f.Name, p) }) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			continue
		}
		inflated := &io.LimitedReader{R: rc, N: budget}
		appendXMLText(ctx, &buf, inflated, maxXMLTokenBytes, maxRawBytes)
		rc.Close()
		budget = inflated.N
	}
	return buf.Bytes()
}

func appendXMLText(ctx context.Context, buf *bytes.Buffer, r io.Reader, tokenLimit int64, rawLimit int) {
	tokenInput := &io.LimitedReader{R: r}
	buffered := bufio.NewReader(tokenInput)
	dec := xml.NewDecoder(buffered)
	for depth := 0; depth < maxXMLDepth && buf.Len() < rawLimit && ctx.Err() == nil; {
		// Bytes read ahead during the previous token count toward the next one.
		tokenInput.N = tokenLimit - int64(buffered.Buffered())
		tok, err := dec.Token()
		if err != nil {
			return
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
		case xml.CharData:
			buf.Write(t[:min(len(t), rawLimit-buf.Len())])
		case xml.EndElement:
			depth--
			if slices.Contains(xmlBreaks, t.Name.Local) {
				buf.WriteByte(' ')
			}
		}
	}
}

// zipInput serves the extractor's sequential ReadAt calls from a read-ahead
// window. Each miss is a range request on S3.
type zipInput struct {
	ctx                context.Context
	src                *io.SectionReader
	directoryBytesLeft int // -1 after the directory has been read
	window             [64 << 10]byte
	start              int64
	length             int
}

func (r *zipInput) ReadAt(p []byte, off int64) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if off < 0 || off >= r.src.Size() {
		return 0, io.EOF
	}
	if r.directoryBytesLeft >= 0 {
		if len(p) > r.directoryBytesLeft {
			return 0, errors.New("zip directory read limit exceeded")
		}
		r.directoryBytesLeft -= len(p)
	}
	index := off - r.start
	if index >= 0 && index <= int64(r.length-len(p)) {
		return copy(p, r.window[index:r.length]), nil
	}
	if len(p) > len(r.window) {
		return r.src.ReadAt(p, off)
	}
	n, err := r.src.ReadAt(r.window[:], off)
	r.start, r.length = off, n
	if err != nil && err != io.EOF {
		return 0, err
	}
	n = copy(p, r.window[:n])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}
