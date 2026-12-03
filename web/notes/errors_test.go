package notes

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWrapErrorNameTooLong(t *testing.T) {
	dir := t.TempDir()
	_, err := os.Create(filepath.Join(dir, strings.Repeat("a", 256)))
	require.Error(t, err)

	jerr := wrapError(err)
	assert.Equal(t, 422, jerr.Status)
	assert.Equal(t, "/data/attributes/title", jerr.Source.Pointer)
	assert.Equal(t, vfs.ErrIllegalFilename.Error(), jerr.Detail)
}
