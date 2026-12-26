package pointer

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/stretchr/testify/require"
)

const docsMime = "application/vnd.twake.docs"

// testSender is the RabbitMQ user of the side service in the tests.
const testSender = "twake-docs"

var testSenderConfig = config.PointerSender{User: testSender, App: "docs-side-service", Mimes: []string{docsMime}}

const ensureItem = `{"op":"ensure","instance":"%s","externalId":"%s","name":"A.docs-note","role":"editor","trashed":false,"asOf":"2026-01-01T00:00:00Z"}`

func batchOf(items ...string) []byte {
	return []byte(`{"app":"docs-side-service","mime":"application/vnd.twake.docs","folder":"Docs","items":[` + strings.Join(items, ",") + `]}`)
}

func sameDomain(host string) (string, error) { return host, nil }

func TestHandleBatchRejectsMalformedEnvelope(t *testing.T) {
	body := []byte(`{"app":"docs","items":[{"instance":"one.test"}]}`)
	err := handleBatch(body, testSenderConfig, func(host string) (string, error) {
		t.Error("resolved an instance from a malformed batch")
		return host, nil
	}, 1, func(*Batch, *BatchItem) error {
		t.Error("applied an item from a malformed batch")
		return nil
	})
	require.ErrorIs(t, err, rabbitmq.ErrMalformed)
}

func TestHandleBatchRejectsInvalidItemsBeforeDispatch(t *testing.T) {
	ensure := fmt.Sprintf(ensureItem, "one.test", "doc")
	for name, other := range map[string]string{
		"drive scope":    `{"op":"ensure","instance":"one.test","externalId":"doc","name":"A.docs-note","scope":"drive","asOf":"2026-01-01T00:00:00Z"}`,
		"dirId no proof": `{"op":"ensure","instance":"one.test","externalId":"doc","name":"A.docs-note","dirId":"dir","asOf":"2026-01-01T00:00:00Z"}`,
		"proof no dirId": `{"op":"ensure","instance":"one.test","externalId":"doc","name":"A.docs-note","proof":"p","asOf":"2026-01-01T00:00:00Z"}`,
		"proof on trash": `{"op":"trash","instance":"one.test","externalId":"doc","dirId":"dir","proof":"p","asOf":"2026-01-01T00:00:00Z"}`,
		"fileId trashed": `{"op":"ensure","instance":"one.test","externalId":"doc","name":"A.docs-note","fileId":"file","trashed":true,"asOf":"2026-01-01T00:00:00Z"}`,
		"member":         `{"op":"ensure","instance":"one.test","externalId":"doc","name":"A.docs-note","member":"bob.test","fallback":{"instance":"one.test","folder":"Docs"},"asOf":"2026-01-01T00:00:00Z"}`,
		"invalid name":   `{"op":"ensure","instance":"one.test","externalId":"doc","name":"Private/title","asOf":"2026-01-01T00:00:00Z"}`,
		"missing asOf":   `{"op":"ensure","instance":"one.test","externalId":"doc","name":"A.docs-note"}`,
		"missing doc id": `{"op":"ensure","instance":"one.test","name":"A.docs-note","asOf":"2026-01-01T00:00:00Z"}`,
		"odd role":       `{"op":"ensure","instance":"one.test","externalId":"doc","name":"A.docs-note","role":"Owner<b>","asOf":"2026-01-01T00:00:00Z"}`,
	} {
		t.Run(name, func(t *testing.T) {
			err := handleBatch(batchOf(ensure, other), testSenderConfig, sameDomain, 1, func(*Batch, *BatchItem) error {
				t.Error("applied an item of a refused batch")
				return nil
			})
			require.ErrorIs(t, err, rabbitmq.ErrMalformed)
			require.NotContains(t, err.Error(), "Private")
		})
	}
}

func TestHandleBatchSettlement(t *testing.T) {
	body := batchOf(
		fmt.Sprintf(ensureItem, " one.test ", "first"),
		fmt.Sprintf(ensureItem, "two.test", "refused"),
		fmt.Sprintf(ensureItem, "one.test", "try"),
		fmt.Sprintf(ensureItem, "two.test", "after"),
	)
	temporary := errors.New("temporary")
	for _, tc := range []struct {
		name               string
		refused, tryErr    error
		malformed, retried bool
	}{
		{name: "all applied"},
		{name: "refused item", refused: errDefinitive, malformed: true},
		{name: "temporary failure wins", refused: errDefinitive, tryErr: temporary, retried: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var attempted []string
			err := handleBatch(body, testSenderConfig, sameDomain, 1, func(b *Batch, it *BatchItem) error {
				require.Equal(t, "docs-side-service", b.App)
				attempted = append(attempted, it.Instance+"/"+it.DocExternalID)
				switch it.DocExternalID {
				case "refused":
					if tc.refused != nil {
						return fmt.Errorf("no folder: %w", tc.refused)
					}
				case "try":
					return tc.tryErr
				}
				return nil
			})
			// Each instance in the order of the batch, every item tried.
			require.Equal(t, []string{"one.test/first", "one.test/try", "two.test/refused", "two.test/after"}, attempted)
			switch {
			case tc.retried:
				require.ErrorIs(t, err, temporary)
				require.NotErrorIs(t, err, rabbitmq.ErrMalformed)
			case tc.malformed:
				require.ErrorIs(t, err, rabbitmq.ErrMalformed)
			default:
				require.NoError(t, err)
			}
		})
	}
}

func TestHandleBatchChecksTheMimeOfTheSender(t *testing.T) {
	never := func(*Batch, *BatchItem) error {
		t.Error("applied an item of a refused batch")
		return nil
	}
	body := batchOf(fmt.Sprintf(ensureItem, "one.test", "doc"))
	err := handleBatch(body, config.PointerSender{App: "docs-side-service", Mimes: []string{"application/vnd.twake.grist"}}, sameDomain, 1, never)
	require.ErrorIs(t, err, rabbitmq.ErrMalformed)
	// The mime type is compared as the VFS stores it.
	withParams := []byte(strings.Replace(string(body), `"mime":"application/vnd.twake.docs"`, `"mime":"application/vnd.twake.docs; v=1"`, 1))
	var seen string
	require.NoError(t, handleBatch(withParams, testSenderConfig, sameDomain, 1, func(b *Batch, _ *BatchItem) error {
		seen = b.Mime
		return nil
	}))
	require.Equal(t, docsMime, seen)
}

// An instance that cannot be read holds only its own items back: the others
// are applied, and the batch goes back to the queue.
func TestHandleBatchAppliesTheOthersOfAnUnresolvedInstance(t *testing.T) {
	down := errors.New("couchdb is down")
	body := batchOf(fmt.Sprintf(ensureItem, "down.test", "doc"), fmt.Sprintf(ensureItem, "one.test", "doc"))
	var applied []string
	err := handleBatch(body, testSenderConfig, func(host string) (string, error) {
		return instanceKeyFrom(host, func(host string) (*instance.Instance, error) {
			if host == "down.test" {
				return nil, down
			}
			return &instance.Instance{Domain: host}, nil
		})
	}, 2, func(_ *Batch, it *BatchItem) error {
		applied = append(applied, it.Instance)
		if it.Instance == "down.test" {
			return down
		}
		return nil
	})
	require.ErrorIs(t, err, down)
	require.NotErrorIs(t, err, rabbitmq.ErrMalformed)
	require.Equal(t, []string{"down.test", "one.test"}, applied)
}

// An unknown instance keys its items by its own domain: their command refuses
// them one by one.
func TestAnUnknownInstanceIsItsOwnKey(t *testing.T) {
	for _, unknown := range []error{instance.ErrNotFound, instance.ErrIllegalDomain} {
		key, err := instanceKeyFrom("gone.test", func(string) (*instance.Instance, error) { return nil, unknown })
		require.NoError(t, err)
		require.Equal(t, "gone.test", key)
	}
}
