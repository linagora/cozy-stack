package session

import (
	"os"
	"path/filepath"
	"testing"

	maxminddb "github.com/oschwald/maxminddb-golang"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOpenGeoDBReusesTheReader(t *testing.T) {
	opened := 0
	openMaxMindDB = func(string) (*maxminddb.Reader, error) {
		opened++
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
}
