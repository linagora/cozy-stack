package instances

import (
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/labstack/echo/v4"
	"testing"
)

func TestDriveEventFixerIsOnlyRoutedInPreview(t *testing.T) {
	config.UseTestFile(t)
	cfg := config.GetConfig()
	previous := cfg.PointerMimes
	defer func() { cfg.PointerMimes = previous }()
	for _, tc := range []struct {
		mimes []string
		want  bool
	}{{nil, false}, {[]string{"application/vnd.twake.docs"}, true}} {
		cfg.PointerMimes = tc.mimes
		e := echo.New()
		Routes(e.Group("/instances"))
		found := false
		for _, r := range e.Routes() {
			if r.Method == "POST" && r.Path == "/instances/:domain/fixers/drive-events" {
				found = true
			}
		}
		if found != tc.want {
			t.Fatal(found, tc.want)
		}
	}
}
