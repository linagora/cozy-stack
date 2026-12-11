package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	maxminddb "github.com/oschwald/maxminddb-golang"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOpenGeoDBReusesTheReader(t *testing.T) {
	opened := 0
	var openErr error
	openMaxMindDB = func(string) (*maxminddb.Reader, error) {
		opened++
		if openErr != nil {
			return nil, openErr
		}
		return &maxminddb.Reader{}, nil
	}
	t.Cleanup(func() {
		openMaxMindDB = maxminddb.Open
		geoDB.file, geoDB.reader = nil, nil
	})

	path := filepath.Join(t.TempDir(), "geo.mmdb")
	require.NoError(t, os.WriteFile(path, []byte("v1"), 0o600))
	first, err := openGeoDB(path)
	require.NoError(t, err)
	again, err := openGeoDB(path)
	require.NoError(t, err)
	assert.Same(t, first, again)
	assert.Equal(t, 1, opened)

	// geoipupdate writes a new file, then renames it
	require.NoError(t, os.WriteFile(path+".new", []byte("v2"), 0o600))
	require.NoError(t, os.Rename(path+".new", path))
	replaced, err := openGeoDB(path)
	require.NoError(t, err)
	assert.NotSame(t, first, replaced)
	assert.Equal(t, 2, opened)

	// Change only the timestamp, then retry a failed reopen of the same file.
	stamp := time.Unix(1, 0)
	require.NoError(t, os.Chtimes(path, stamp, stamp))
	openErr = os.ErrPermission
	failed, err := openGeoDB(path)
	require.ErrorIs(t, err, os.ErrPermission)
	assert.Nil(t, failed)
	openErr = nil
	updated, err := openGeoDB(path)
	require.NoError(t, err)
	require.NotNil(t, updated)
	assert.NotSame(t, replaced, updated)
	assert.Equal(t, 4, opened)

	require.NoError(t, os.Remove(path))
	missing, err := openGeoDB(path)
	require.ErrorIs(t, err, os.ErrNotExist)
	assert.Nil(t, missing)
	assert.Equal(t, 4, opened)
}
