package main

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestTimeZonesAreEmbedded(t *testing.T) {
	// Debian only has this old name in tzdata-legacy.
	_, err := time.LoadLocation("Europe/Kiev")
	require.NoError(t, err)
}
