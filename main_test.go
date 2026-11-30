package main

import (
	"go/build"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTimeZonesAreEmbedded(t *testing.T) {
	// The import is checked, as loading a zone also works with the zones of the
	// host or of the Go installation.
	pkg, err := build.ImportDir(".", 0)
	require.NoError(t, err)
	require.Contains(t, pkg.Imports, "time/tzdata")
}
