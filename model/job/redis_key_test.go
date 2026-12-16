package job

import (
	"testing"

	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/stretchr/testify/assert"
)

func TestDBKey(t *testing.T) {
	assert.Equal(t, "alice", dbKey(prefixer.NewPrefixer(0, "alice.example.net", "alice")))
	assert.Equal(t, "bob%2", dbKey(prefixer.NewPrefixer(2, "bob.example.net", "bob")))
	// Read back as cluster 0 without it, which is not the global CouchDB
	assert.Equal(t, "global%-1", dbKey(prefixer.GlobalPrefixer))
}
