package pointer

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseBatch(t *testing.T) {
	valid := map[string]any{"app": "docs-side-service", "mime": "application/vnd.twake.docs", "folder": "Docs",
		"items": []any{map[string]any{"op": "remove", "instance": "a", "externalId": "d", "asOf": "2026-11-27T10:00:00Z"}}}
	b, err := ParseBatch(mustJSON(t, valid))
	require.NoError(t, err)
	assert.Len(t, b.Items, 1)

	tooMany := make([]any, MaxItems+1)
	for i := range tooMany {
		tooMany[i] = valid["items"].([]any)[0]
	}
	valid["items"] = tooMany[:MaxItems]
	b, err = ParseBatch(mustJSON(t, valid))
	require.NoError(t, err)
	require.Len(t, b.Items, MaxItems)

	for name, change := range map[string]func(map[string]any){
		"no app":    func(m map[string]any) { delete(m, "app") },
		"no mime":   func(m map[string]any) { delete(m, "mime") },
		"no items":  func(m map[string]any) { m["items"] = []any{} },
		"too large": func(m map[string]any) { m["items"] = tooMany },
	} {
		t.Run(name, func(t *testing.T) {
			m := map[string]any{}
			for k, v := range valid {
				m[k] = v
			}
			change(m)
			_, err := ParseBatch(mustJSON(t, m))
			assert.ErrorIs(t, err, rabbitmq.ErrMalformed)
		})
	}
	_, err = ParseBatch([]byte("{"))
	assert.ErrorIs(t, err, rabbitmq.ErrMalformed)
}
func TestInvalidBatchFolderIsStillAnItemError(t *testing.T) {
	for _, op := range []string{OpRemove, OpTrash, OpRestore} {
		t.Run(op, func(t *testing.T) {
			batch, err := ParseBatch(mustJSON(t, Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Notes/Subfolder",
				Items: []BatchItem{{Op: op, Instance: "fixture.example.net", ExternalID: "doc", AsOf: time.Now().UTC()}},
			}))
			require.NoError(t, err)
			err = batch.Items[0].check(batch)
			require.ErrorContains(t, err, "invalid folder")
			require.NotErrorIs(t, err, rabbitmq.ErrMalformed)
		})
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	require.NoError(t, err)
	return b
}
