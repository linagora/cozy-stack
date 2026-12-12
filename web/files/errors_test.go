package files

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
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

func TestCheckDestroyable(t *testing.T) {
	assert.NoError(t, CheckDestroyable(nil))
	assert.NoError(t, CheckDestroyable(&vfs.DirDoc{DocID: "0123456789abcdef"}))

	for _, id := range []string{consts.RootDirID, consts.TrashDirID} {
		err := CheckDestroyable(&vfs.DirDoc{DocID: id})
		require.ErrorIs(t, err, vfs.ErrForbiddenDirDestroy)

		jerr := wrapVfsError(err)
		require.NotNil(t, jerr)
		assert.Equal(t, 403, jerr.Status)
	}
}
