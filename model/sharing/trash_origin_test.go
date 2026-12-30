package sharing

import (
	"testing"

	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/stretchr/testify/require"
)

// The trace reads the sharings of the instance on its own CouchDB cluster.
func TestTheTraceReadsTheClusterOfTheInstance(t *testing.T) {
	db := prefixer.NewPrefixer(2, "alice.example.net", "alice-prefix")
	inst := traceInstance(db)
	require.Equal(t, 2, inst.DBCluster())
	require.Equal(t, "alice-prefix", inst.DBPrefix())
	require.Equal(t, "alice.example.net", inst.DomainName())
}
