package files

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWrapVfsErrorNameTooLong(t *testing.T) {
	dir := t.TempDir()
	_, err := os.Create(filepath.Join(dir, strings.Repeat("a", 256)))
	require.Error(t, err)

	jerr := wrapVfsError(err)
	require.NotNil(t, jerr)
	assert.Equal(t, 422, jerr.Status)
	assert.Equal(t, "name", jerr.Source.Parameter)
	assert.Equal(t, vfs.ErrIllegalFilename.Error(), jerr.Detail)
	assert.NotContains(t, jerr.Detail, dir)
}
