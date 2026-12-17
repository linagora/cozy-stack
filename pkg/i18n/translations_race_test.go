package i18n

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
)

const racePO = `
msgid "race key"
msgstr "clé de course"
`

// LoadLocale runs on every render of a page or mail of a context with a
// dynamic locale, while every Translate of every instance reads the same map:
// under -race, or as a fatal concurrent map access, this fails without a lock.
func TestLoadLocaleConcurrentWithTranslate(t *testing.T) {
	LoadLocale("fr", "racectx", []byte(racePO))

	var wg sync.WaitGroup
	var wrong atomic.Int64
	var lastWrong atomic.Value
	start := make(chan struct{})

	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			for j := 0; j < 60; j++ {
				LoadLocale("fr", "racectx", []byte(racePO))
				LoadLocale("fr", fmt.Sprintf("racectx-%d-%d", i, j), []byte(racePO))
			}
		}(i)
	}
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for j := 0; j < 1500; j++ {
				if got := Translate("race key", "fr", "racectx"); got != "clé de course" {
					wrong.Add(1)
					lastWrong.Store(got)
				}
			}
		}()
	}
	close(start)
	wg.Wait()

	if n := wrong.Load(); n > 0 {
		t.Errorf("Translate returned a wrong translation %d times while LoadLocale ran (last: %q)",
			n, lastWrong.Load())
	}
}
