package statik

import (
	"os"
	"testing"

	fs "github.com/cozy/cozy-stack/pkg/assets/statik"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/stretchr/testify/require"
)

// TestBundledLocalesMatchSources fails when a locale was changed in assets/
// without running `go generate ./web` to refresh the bundle.
func TestBundledLocalesMatchSources(t *testing.T) {
	for _, locale := range consts.SupportedLocales {
		path := "locales/" + locale + ".po"
		t.Run(path, func(t *testing.T) {
			asset := fs.GetAsset("/" + path)
			require.NotNil(t, asset)
			source, err := os.ReadFile("../../assets/" + path)
			require.NoError(t, err)
			require.Equal(t, source, asset.GetData(), "run `go generate ./web`")
		})
	}
}
