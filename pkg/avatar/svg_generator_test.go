package avatar

import (
	"encoding/base64"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func Test_Initials_SVG(t *testing.T) {
	svc := NewService(nil, "")
	for _, test := range []struct{ testname, filename, initials string }{
		{"AnonymousSVG", "./testdata/anonymous.svg", ""},
		{"WWInitialsSVG", "./testdata/ww.svg", "Winston Wombat"},
	} {
		t.Run(test.testname, func(t *testing.T) {
			data, contentType, err := svc.GenerateInitials(test.initials, func(familyName, style, weight string) ([]byte, error) {
				return []byte("invalid test font data"), nil
			}, EmbedFont)
			require.NoError(t, err)

			rawExpected, err := os.ReadFile(test.filename)
			require.NoError(t, err)

			require.Equal(t, contentType, "image/svg+xml")
			require.Equal(t, string(data), string(rawExpected), "images don't have the same data")
		})
	}
}

// Right after a start the font cache is empty, and parallel avatar requests
// fill it together.
func TestSvgForAvatarConcurrentFontLoad(t *testing.T) {
	saved := fontCache.Load()
	defer fontCache.Store(saved)

	loader := func(_, _, _ string) ([]byte, error) {
		time.Sleep(time.Millisecond)
		return []byte("race-font-data"), nil
	}
	want := base64.StdEncoding.EncodeToString([]byte("race-font-data"))

	for round := 0; round < 100; round++ {
		fontCache.Store(nil)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				<-start
				svg, _, err := SvgForAvatar("AB", uint(i), false, false, loader)
				if err != nil || !strings.Contains(string(svg), want) {
					t.Errorf("round %d: avatar without the font (err: %v)", round, err)
				}
			}(i)
		}
		close(start)
		wg.Wait()
	}
}
