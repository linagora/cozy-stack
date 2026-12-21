package pointer

import (
	"errors"
	"fmt"
	"testing"

	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/require"
)

func TestHandleBatchRejectsMalformedEnvelope(t *testing.T) {
	body := []byte(`{"app":"docs","items":[{"instance":"one.test"}]}`)
	err := handleBatch(body, func(host string) string {
		t.Error("resolved an instance from a malformed batch")
		return host
	}, 1, func(*Batch, *BatchItem) error {
		t.Error("applied an item from a malformed batch")
		return nil
	})
	require.ErrorIs(t, err, rabbitmq.ErrMalformed)
}

func TestHandleBatchItemFailures(t *testing.T) {
	body := []byte(`{
		"app":" docs ", "mime":"application/x-docs",
		"items":[
			{"op":"remove","instance":" one.test ","externalId":"before","asOf":"2026-01-01T00:00:00Z"},
			{"op":"remove","instance":" one.test ","externalId":"try","asOf":"2026-01-01T00:00:00Z"},
			{"op":"ensure","instance":" one.test ","externalId":"invalid","name":"Private/filename","asOf":"2026-01-01T00:00:00Z"},
			{"op":"remove","instance":" one.test ","externalId":"refused","asOf":"2026-01-01T00:00:00Z"},
			{"op":"remove","instance":" one.test ","externalId":" after ","asOf":"2026-01-01T00:00:00Z"}
		]
	}`)
	temporary := errors.New("temporary application failure")
	for _, tc := range []struct {
		name   string
		tryErr error
	}{
		{"definitive items only", nil},
		{"retryable item too", temporary},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldHooks := logrus.StandardLogger().ReplaceHooks(make(logrus.LevelHooks))
			t.Cleanup(func() { logrus.StandardLogger().ReplaceHooks(oldHooks) })
			logs := logtest.NewGlobal()

			var attempted []string
			var warningsBeforeApply []int
			err := handleBatch(body, func(host string) string { return host }, 2, func(b *Batch, it *BatchItem) error {
				if b.App != "docs" || it.Instance != "one.test" {
					t.Errorf("applier received an unnormalized app or instance: %q, %q", b.App, it.Instance)
				}
				attempted = append(attempted, it.DocExternalID)
				warningsBeforeApply = append(warningsBeforeApply, len(logs.AllEntries()))
				switch it.DocExternalID {
				case "refused":
					return fmt.Errorf("destination refused: %w", errDefinitive)
				case "try":
					return tc.tryErr
				}
				return nil
			})
			require.Equal(t, []string{"before", "try", "refused", "after"}, attempted)
			require.Equal(t, []int{0, 0, 1, 1}, warningsBeforeApply)
			entries := logs.AllEntries()
			require.Len(t, entries, 1)
			require.Equal(t, logrus.WarnLevel, entries[0].Level)
			require.Equal(t, "Skipped invalid pointer batch item", entries[0].Message)
			require.Equal(t, logrus.Fields{"nspace": "pointer"}, entries[0].Data)
			if tc.tryErr == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tc.tryErr)
				require.NotErrorIs(t, err, rabbitmq.ErrMalformed)
			}
		})
	}
}
