package vfsafero

import (
	"strings"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTempFilePrefix(t *testing.T) {
	assert.Equal(t, "foo.txt", tempFilePrefix("foo.txt"))

	// The prefix is cut on a rune boundary ("é" is 2 bytes)
	assert.Equal(t, strings.Repeat("a", 200), tempFilePrefix(strings.Repeat("a", 255)))
	assert.Equal(t, "a"+strings.Repeat("é", 99), tempFilePrefix("a"+strings.Repeat("é", 127)))

	// The temporary file for a name of 255 bytes can be created on the disk
	fs := afero.NewBasePathFs(afero.NewOsFs(), t.TempDir())
	f, err := afero.TempFile(fs, "/", tempFilePrefix(strings.Repeat("a", 255)))
	require.NoError(t, err)
	assert.NoError(t, f.Close())
}
