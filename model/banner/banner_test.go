package banner

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/metadata"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var now = time.Date(2026, 7, 22, 12, 0, 0, 0, time.UTC)

const gigabyte = 1000 * 1000 * 1000

func TestEvaluateQuotaLevels(t *testing.T) {
	states := func(pool, member string) *instance.QuotaStates {
		return &instance.QuotaStates{
			Pool:   &instance.QuotaState{Level: pool, Limit: 10 * gigabyte},
			Member: &instance.QuotaState{Level: member, Limit: gigabyte},
		}
	}
	assert.Nil(t, EvaluateQuotaLevels(states("warning", "ok"), QuotaState{}, now), "no banner for a pool warning")
	assert.Equal(t, BannerIDQuotaAlmostFull, EvaluateQuotaLevels(states("critical", "ok"), QuotaState{}, now).BannerID)
	assert.Equal(t, BannerIDQuotaExceeded, EvaluateQuotaLevels(states("exceeded", "ok"), QuotaState{}, now).BannerID)
	assert.Equal(t, BannerIDQuotaExceeded, EvaluateQuotaLevels(states("ok", "exceeded"), QuotaState{}, now).BannerID)
}

func TestEvaluateQuotaFollowed(t *testing.T) {
	states := func(pool string) *instance.QuotaStates {
		return &instance.QuotaStates{Pool: &instance.QuotaState{Level: pool, Limit: 10 * gigabyte}}
	}
	fine := QuotaState{Used: gigabyte, Quota: 10 * gigabyte}
	nearlyFull := QuotaState{Used: 9 * gigabyte, Quota: 10 * gigabyte}
	full := QuotaState{Used: 10 * gigabyte, Quota: 10 * gigabyte}
	assert.Nil(t, EvaluateQuotaFollowed(states("ok"), fine, now))
	assert.Equal(t, BannerIDQuotaAlmostFull, EvaluateQuotaFollowed(states("critical"), fine, now).BannerID, "the pool")
	assert.Equal(t, BannerIDQuotaAlmostFull, EvaluateQuotaFollowed(states("ok"), nearlyFull, now).BannerID, "the disk quota of the instance")
	assert.Equal(t, BannerIDQuotaExceeded, EvaluateQuotaFollowed(states("critical"), full, now).BannerID, "the disk quota refuses the writes")
	assert.Equal(t, BannerIDQuotaExceeded, EvaluateQuotaFollowed(states("exceeded"), nearlyFull, now).BannerID, "the pool refuses the writes")
	assert.Nil(t, EvaluateQuotaFollowed(states("ok"), QuotaState{Used: 10 * gigabyte}, now), "no disk quota")
}

func TestEvaluateQuota(t *testing.T) {
	t.Run("no banner below the warning threshold", func(t *testing.T) {
		assert.Nil(t, EvaluateQuota(QuotaState{Used: 5 * gigabyte, Quota: 10 * gigabyte}, now))
	})

	t.Run("a warning once the threshold is crossed", func(t *testing.T) {
		b := EvaluateQuota(QuotaState{Used: 9 * gigabyte, Quota: 10 * gigabyte}, now)
		require.NotNil(t, b)
		assert.Equal(t, "quota.almost-full", b.BannerID)
		assert.Equal(t, SeverityWarning, b.Severity)
		assert.True(t, b.Dismissible)
	})

	t.Run("an error once the quota is reached", func(t *testing.T) {
		b := EvaluateQuota(QuotaState{Used: 10 * gigabyte, Quota: 10 * gigabyte}, now)
		require.NotNil(t, b)
		assert.Equal(t, "quota.exceeded", b.BannerID)
		assert.Equal(t, SeverityError, b.Severity)
		assert.False(t, b.Dismissible, "a blocking state is not dismissible")
	})

	t.Run("no banner when the quota is unlimited", func(t *testing.T) {
		assert.Nil(t, EvaluateQuota(QuotaState{Used: 500 * gigabyte, Quota: 0}, now))
	})

	t.Run("a call to action only when the target is known", func(t *testing.T) {
		without := EvaluateQuota(QuotaState{Used: 10 * gigabyte, Quota: 10 * gigabyte}, now)
		require.NotNil(t, without)
		assert.Nil(t, without.CTA, "no link is better than one pointing nowhere")

		with := EvaluateQuota(QuotaState{
			Used: 10 * gigabyte, Quota: 10 * gigabyte,
			SettingsURL: "https://jdoe-settings.example.org/#/subscription",
		}, now)
		require.NotNil(t, with)
		require.NotNil(t, with.CTA)
		assert.Equal(t, "https://jdoe-settings.example.org/#/subscription", with.CTA.URL)
	})

	t.Run("escalating mints a new identifier so a dismissal does not carry over", func(t *testing.T) {
		warning := EvaluateQuota(QuotaState{Used: 9 * gigabyte, Quota: 10 * gigabyte}, now)
		reached := EvaluateQuota(QuotaState{Used: 10 * gigabyte, Quota: 10 * gigabyte}, now)
		require.NotNil(t, warning)
		require.NotNil(t, reached)
		assert.NotEqual(t, warning.BannerID, reached.BannerID)
	})
}

func TestMerge(t *testing.T) {
	dismissedAt := now.Add(-24 * time.Hour)

	t.Run("keeps a dismissal when the occurrence is the same", func(t *testing.T) {
		stored := &Banner{DocID: "abc", DocRev: "1-aaa", BannerID: "quota.almost-full", DismissedAt: &dismissedAt}
		fresh := &Banner{BannerID: "quota.almost-full", Text: "updated wording"}

		merged := Merge(fresh, stored)

		assert.Equal(t, "abc", merged.DocID)
		assert.Equal(t, "1-aaa", merged.DocRev)
		require.NotNil(t, merged.DismissedAt)
		assert.Equal(t, dismissedAt, *merged.DismissedAt)
	})

	t.Run("clears a dismissal when the occurrence changed", func(t *testing.T) {
		stored := &Banner{DocID: "abc", BannerID: "quota.almost-full", DismissedAt: &dismissedAt}
		fresh := &Banner{BannerID: "quota.exceeded"}

		merged := Merge(fresh, stored)

		assert.Nil(t, merged.DismissedAt, "a new occurrence has to be seen again")
	})

	t.Run("leaves a first materialization untouched", func(t *testing.T) {
		fresh := &Banner{BannerID: "quota.exceeded"}
		merged := Merge(fresh, nil)
		assert.Empty(t, merged.DocID)
		assert.Nil(t, merged.DismissedAt)
	})
}

func TestChanged(t *testing.T) {
	base := &Banner{BannerID: "quota.exceeded", Severity: SeverityError, Text: "full"}

	t.Run("an identical evaluation does not rewrite the document", func(t *testing.T) {
		same := *base
		assert.False(t, changed(&same, base))
	})

	t.Run("new wording rewrites it", func(t *testing.T) {
		other := *base
		other.Text = "still full"
		assert.True(t, changed(&other, base))
	})

	t.Run("a call to action appearing or disappearing rewrites it", func(t *testing.T) {
		withCTA := *base
		withCTA.CTA = &CTA{Label: "Upgrade", URL: "https://example.org"}
		assert.True(t, changed(&withCTA, base))
		assert.True(t, changed(base, &withCTA))
	})
}

func TestEvaluateQuotaDocumentShape(t *testing.T) {
	state := QuotaState{
		Used: 9 * gigabyte, Quota: 10 * gigabyte, Locale: "fr",
		SettingsURL: "https://jdoe-settings.example.org/#/subscription",
	}

	t.Run("the rule states no window, so the occurrence keeps its own start", func(t *testing.T) {
		b := EvaluateQuota(state, now)
		require.NotNil(t, b)
		assert.Nil(t, b.StartsAt, "a re-evaluation must not move the moment the occurrence began")
		assert.Equal(t, now, b.Source.At, "which is what Materialize starts a first one at")
	})

	t.Run("the text is localized, and lang says which language it is in", func(t *testing.T) {
		b := EvaluateQuota(state, now)
		require.NotNil(t, b)
		assert.Equal(t, "fr", b.Lang)
		assert.NotEqual(t, textQuotaAlmostFull, b.Text, "the message id must not reach the document")

		english := state
		english.Locale = "en"
		assert.NotEqual(t, b.Text, EvaluateQuota(english, now).Text)
	})

	t.Run("an instance with no locale falls back rather than claiming none", func(t *testing.T) {
		noLocale := state
		noLocale.Locale = ""
		b := EvaluateQuota(noLocale, now)
		require.NotNil(t, b)
		assert.Equal(t, "en", b.Lang)
	})

	t.Run("a call to action on any other scheme is dropped", func(t *testing.T) {
		for _, raw := range []string{
			"javascript:alert(1)",
			"http://jdoe-settings.example.org/",
			"/relative",
			"https://",
			"://broken",
		} {
			state := state
			state.SettingsURL = raw
			b := EvaluateQuota(state, now)
			require.NotNil(t, b)
			assert.Nil(t, b.CTA, "%q must not reach the document", raw)
		}
	})
}

func TestMergeCarriesTheWindowForward(t *testing.T) {
	began := now.Add(-72 * time.Hour)

	t.Run("the same occurrence keeps the moment it started", func(t *testing.T) {
		stored := &Banner{DocID: "abc", BannerID: BannerIDQuotaAlmostFull, StartsAt: &began}
		fresh := &Banner{BannerID: BannerIDQuotaAlmostFull}

		merged := Merge(fresh, stored)

		require.NotNil(t, merged.StartsAt)
		assert.Equal(t, began, *merged.StartsAt)
	})

	t.Run("a new occurrence forgets it", func(t *testing.T) {
		stored := &Banner{DocID: "abc", BannerID: BannerIDQuotaAlmostFull, StartsAt: &began}
		fresh := &Banner{BannerID: BannerIDQuotaExceeded}

		merged := Merge(fresh, stored)

		assert.Nil(t, merged.StartsAt, "Materialize starts a new occurrence at the decision")
	})

	t.Run("a stated window replaces the stored start", func(t *testing.T) {
		moved := now.Add(72 * time.Hour)
		ends := moved.Add(24 * time.Hour)
		stored := &Banner{DocID: "abc", BannerID: BannerIDQuotaAlmostFull, StartsAt: &began}
		fresh := &Banner{BannerID: BannerIDQuotaAlmostFull, StartsAt: &moved, EndsAt: &ends}

		merged := Merge(fresh, stored)

		require.NotNil(t, merged.StartsAt)
		assert.Equal(t, moved, *merged.StartsAt,
			"a producer moving its own window gets the window it asked for")
	})

	t.Run("an omitted start is not carried into an inverted window", func(t *testing.T) {
		ends := began.Add(-24 * time.Hour)
		stored := &Banner{DocID: "abc", BannerID: BannerIDQuotaAlmostFull, StartsAt: &began}
		fresh := &Banner{BannerID: BannerIDQuotaAlmostFull, EndsAt: &ends}

		merged := Merge(fresh, stored)

		assert.Nil(t, merged.StartsAt, "a start after the end would never display")
	})

	t.Run("merging does not write through to the evaluated banner", func(t *testing.T) {
		fresh := &Banner{BannerID: BannerIDQuotaExceeded, CTA: &CTA{Label: "Upgrade"}}
		merged := Merge(fresh, nil)
		stamp(merged, now)

		assert.Nil(t, fresh.Metadata, "stamping the merged copy must not reach the caller's banner")
		assert.NotSame(t, fresh.CTA, merged.CTA)
	})
}

func TestChangedCoversEveryProducedField(t *testing.T) {
	later := now.Add(24 * time.Hour)
	base := &Banner{
		BannerID: BannerIDQuotaExceeded, Category: CategoryQuota, Severity: SeverityError,
		Surface: SurfaceBanner, Text: "full", Lang: "en", Priority: 100, StartsAt: &now,
	}

	t.Run("a moved validity window rewrites it", func(t *testing.T) {
		other := *base
		other.EndsAt = &later
		assert.True(t, changed(&other, base))
		assert.True(t, changed(base, &other))
	})

	t.Run("a different category rewrites it", func(t *testing.T) {
		other := *base
		other.Category = CategorySystem
		assert.True(t, changed(&other, base))
	})

	t.Run("an equal window does not", func(t *testing.T) {
		sameInstant := now.In(time.FixedZone("CEST", 2*60*60))
		other := *base
		other.StartsAt = &sameInstant
		assert.False(t, changed(&other, base), "the same instant in another zone is not a change")
	})
}

func TestEvaluateQuotaFillsEveryContractField(t *testing.T) {
	b := EvaluateQuota(QuotaState{
		Used: 9 * gigabyte, Quota: 10 * gigabyte, Locale: "fr",
		SettingsURL: "https://jdoe-settings.example.org/#/subscription",
	}, now)
	require.NotNil(t, b)

	// The published contract lists cta, dismissedAt and endsAt as the only
	// fields a client may find missing. Everything else is always present.
	assert.Equal(t, BannerIDQuotaAlmostFull, b.BannerID)
	assert.Equal(t, CategoryQuota, b.Category)
	assert.Equal(t, SeverityWarning, b.Severity)
	assert.Equal(t, SurfaceBanner, b.Surface)
	assert.Equal(t, "Supprimez des fichiers ou changez d'offre pour obtenir plus d'espace de stockage.", b.Text)
	assert.Equal(t, "fr", b.Lang)
	assert.True(t, b.Dismissible)
	assert.Equal(t, 50, b.Priority)
	assert.Nil(t, b.StartsAt, "Materialize fills the window a rule states none of")
	assert.Equal(t, TriggerUsageThreshold, b.Source.Trigger)
	assert.Equal(t, now, b.Source.At)
	assert.Nil(t, b.DismissedAt)
}

func TestStampRepairsAnAdoptedEnvelope(t *testing.T) {
	t.Run("an application authored envelope is corrected, not trusted", func(t *testing.T) {
		b := &Banner{BannerID: BannerIDQuotaExceeded, Metadata: &metadata.CozyMetadata{
			CreatedByApp: "drive", DocTypeVersion: "7",
		}}

		stamp(b, now)

		assert.Equal(t, stackAuthor, b.Metadata.CreatedByApp)
		assert.Equal(t, DocTypeVersion, b.Metadata.DocTypeVersion)
		assert.Equal(t, metadata.MetadataVersion, b.Metadata.MetadataVersion,
			"the contract has metadataVersion on every banner")
		assert.Equal(t, now, b.Metadata.CreatedAt, "a zero createdAt is not publishable")
	})

	t.Run("an envelope the stack has to repair is rewritten even when the wording matches", func(t *testing.T) {
		stored := &Banner{
			DocID: "abc", BannerID: BannerIDQuotaExceeded, Text: "full",
			Metadata: &metadata.CozyMetadata{CreatedByApp: "drive", MetadataVersion: 1, DocTypeVersion: DocTypeVersion},
		}
		merged := Merge(&Banner{BannerID: BannerIDQuotaExceeded, Text: "full"}, stored)
		stamp(merged, now)

		assert.True(t, changed(merged, stored),
			"a document clients drop as untrusted must not be left alone")
	})
}

func TestAModalAlwaysHasAWayOut(t *testing.T) {
	t.Run("a blocking dialog with no action becomes closable", func(t *testing.T) {
		b := &Banner{Surface: SurfaceModal, Dismissible: false}
		ensureEscapable(b)
		assert.True(t, b.Dismissible, "a reload is not a way out, it brings the same banner back")
	})

	t.Run("a blocking dialog with an action is left alone", func(t *testing.T) {
		b := &Banner{Surface: SurfaceModal, Dismissible: false, CTA: &CTA{Label: "Pay", URL: "https://x.example"}}
		ensureEscapable(b)
		assert.False(t, b.Dismissible, "the call to action is the way out")
	})

	t.Run("an inline banner is never forced open", func(t *testing.T) {
		b := &Banner{Surface: SurfaceBanner, Dismissible: false}
		ensureEscapable(b)
		assert.False(t, b.Dismissible, "a banner does not cover the application")
	})
}
