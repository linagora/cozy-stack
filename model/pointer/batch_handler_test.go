package pointer

import (
	"errors"
	"fmt"
	"testing"

	"github.com/cozy/cozy-stack/pkg/rabbitmq"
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
			{"op":"unknown","instance":" one.test ","externalId":"invalid","asOf":"2026-01-01T00:00:00Z"},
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
			var attempted []string
			err := handleBatch(body, func(host string) string { return host }, 2, func(b *Batch, it *BatchItem) error {
				if b.App != "docs" || it.Instance != "one.test" {
					t.Errorf("applier received an unnormalized app or instance: %q, %q", b.App, it.Instance)
				}
				attempted = append(attempted, it.DocExternalID)
				switch it.DocExternalID {
				case "refused":
					return fmt.Errorf("destination refused: %w", errDefinitive)
				case "try":
					return tc.tryErr
				}
				return nil
			})
			require.Equal(t, []string{"before", "try", "refused", "after"}, attempted)
			if tc.tryErr == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tc.tryErr)
				require.NotErrorIs(t, err, rabbitmq.ErrMalformed)
			}
		})
	}
}
