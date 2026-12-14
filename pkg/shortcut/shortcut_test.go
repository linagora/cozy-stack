package shortcut

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestShortcut(t *testing.T) {
	link := "https://alice-drive.cozy.example/"
	buf := Generate(link)
	res, err := Parse(bytes.NewReader(buf))
	assert.NoError(t, err)
	assert.Equal(t, link, res.URL)
}

func TestShortcutUnixFileFormat(t *testing.T) {
	link := "https://alice-drive.cozy.example/"
	buf := Generate(link)
	buf = bytes.ReplaceAll(buf, []byte{'\r'}, []byte{})
	res, err := Parse(bytes.NewReader(buf))
	assert.NoError(t, err)
	assert.Equal(t, link, res.URL)
}

func TestCheckURL(t *testing.T) {
	for _, u := range []string{"https://cozy.example/", "file:///C:/x.txt", "mailto:a@b.c", "smb://srv/share", "https://example.com/50%-off", "%zz"} {
		assert.NoError(t, CheckURL(u), u)
	}
	for _, u := range []string{"javascript:alert(1)", " JavaScript:alert(1)", "data:text/html,x", "VBScript:x", "java\tscript:x", "\x01javascript:x"} {
		assert.ErrorIs(t, CheckURL(u), ErrInvalidURL, u)
	}
}

func TestParseReadsABoundedPart(t *testing.T) {
	// A .url file is a few lines: a huge upload with this extension must not
	// be read whole. The upload goes on when the extractor stops reading.
	buf := append([]byte("[InternetShortcut]\n"), bytes.Repeat([]byte{'\n'}, 2*MaxSize)...)
	buf = append(buf, []byte("URL=https://late.example/\n")...)
	r := bytes.NewReader(buf)
	res, err := Parse(r)
	assert.NoError(t, err)
	assert.Empty(t, res.URL)
	assert.Equal(t, len(buf)-MaxSize, r.Len())
}
