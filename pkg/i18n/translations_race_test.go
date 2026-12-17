package i18n

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/leonelquinteros/gotext"
)

const (
	raceContextPO = `
msgid "race context key"
msgstr "valeur du contexte"
`
	raceLocalePO = `
msgid "race locale key"
msgstr "valeur de la locale"
`
	raceDefaultPO = `
msgid "race default key"
msgstr "default value"
`
)

// isolateTranslations gives the test an empty translations map and puts the
// shared one back at the end. The tests of this package don't run in parallel.
func isolateTranslations(t *testing.T) {
	translationsMu.Lock()
	saved := translations
	translations = make(map[string]*gotext.Po)
	translationsMu.Unlock()
	t.Cleanup(func() {
		translationsMu.Lock()
		translations = saved
		translationsMu.Unlock()
	})
}

// LoadLocale runs on every render of a page or mail of a context with a
// dynamic locale, while every Translate of every instance reads the same map:
// under -race, or as a fatal concurrent map access, this fails without a lock.
// The readers reach each of the three lookups of Translate: the context, the
// locale, and the default locale.
func TestLoadLocaleConcurrentWithTranslate(t *testing.T) {
	const (
		ctx         = "racectx"
		locale      = "xx-race"
		otherLocale = "yy-race"
		missingCtx  = "racectx-missing"
	)
	isolateTranslations(t)

	LoadLocale(locale, ctx, []byte(raceContextPO))
	LoadLocale(locale, "", []byte(raceLocalePO))
	LoadLocale(consts.DefaultLocale, "", []byte(raceDefaultPO))

	lookups := []struct {
		key, locale, context, want string
	}{
		{"race context key", locale, ctx, "valeur du contexte"},
		{"race locale key", locale, missingCtx, "valeur de la locale"},
		{"race default key", otherLocale, missingCtx, "default value"},
	}

	var wg sync.WaitGroup
	var wrong atomic.Int64
	var lastWrong atomic.Value
	start := make(chan struct{})

	// Writers: the render of a page in a customised context reloads its
	// locale (same keys), and other contexts load theirs (new keys).
	for i := range 8 {
		wg.Go(func() {
			<-start
			for j := range 60 {
				LoadLocale(locale, ctx, []byte(raceContextPO))
				LoadLocale(locale, "", []byte(raceLocalePO))
				LoadLocale(consts.DefaultLocale, "", []byte(raceDefaultPO))
				LoadLocale(locale, fmt.Sprintf("%s-%d-%d", ctx, i, j), []byte(raceContextPO))
			}
		})
	}
	// Readers: the templates' t func, the mails, the notifications.
	for range 8 {
		wg.Go(func() {
			<-start
			for j := range 1500 {
				l := lookups[j%len(lookups)]
				if got := Translate(l.key, l.locale, l.context); got != l.want {
					wrong.Add(1)
					lastWrong.Store(fmt.Sprintf("%s: %q", l.key, got))
				}
			}
		})
	}
	close(start)
	wg.Wait()

	if n := wrong.Load(); n > 0 {
		t.Errorf("Translate returned a wrong translation %d times while LoadLocale ran (last: %s)",
			n, lastWrong.Load())
	}
}
