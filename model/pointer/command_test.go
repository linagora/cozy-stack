package pointer

import (
	"bytes"
	"encoding/json"
	"strconv"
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
	require.Len(t, b.Items, 1)
	assert.Equal(t, OpRemove, b.Items[0].Op)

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

func TestParseBatchDocumentExternalIDs(t *testing.T) {
	b, err := ParseBatch([]byte(`{
		"app": "docs-side-service", "mime": "application/vnd.twake.docs", "folder": "Docs",
		"items": [
			{"op": "remove", "instance": "a", "externalId": "source-doc", "fileId": "cozy-pointer", "asOf":"2026-11-27T10:00:00Z"},
			{"op": "sync", "instance": "a", "scope": "personal", "asOf":"2026-11-27T10:00:00Z",
			 "wanted": [{"externalId": "wanted-doc", "name": "Note.docs-note"}]}
		]
	}`))
	require.NoError(t, err)
	require.Len(t, b.Items, 2)
	assert.Equal(t, "source-doc", b.Items[0].DocExternalID)
	assert.Equal(t, "cozy-pointer", b.Items[0].FileID)
	require.Len(t, b.Items[1].Wanted, 1)
	assert.Equal(t, "wanted-doc", b.Items[1].Wanted[0].DocExternalID)
}

func TestParseBatchByteLimit(t *testing.T) {
	const previewLimit = 16_777_216
	wanted := make([]Wanted, MaxWanted)
	for i := range wanted {
		wanted[i] = Wanted{DocExternalID: "doc-" + strconv.Itoa(i), Name: "Café & plans.docs-note", Role: "editor"}
	}
	valid := mustJSON(t, Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Docs",
		Items: []BatchItem{{Op: OpSync, Instance: "fixture.example.net", Scope: ScopePersonal, Wanted: wanted}},
	})
	require.Less(t, len(valid), previewLimit)
	exact := append(valid, bytes.Repeat([]byte(" "), previewLimit-len(valid))...)
	require.Len(t, exact, previewLimit)
	batch, err := ParseBatch(exact)
	require.NoError(t, err)
	require.Len(t, batch.Items, 1)
	require.Equal(t, wanted, batch.Items[0].Wanted)

	excess := append(exact, ' ')
	require.Len(t, excess, previewLimit+1)
	for _, first := range []byte{'{', '!'} {
		excess[0] = first // The byte guard must precede JSON syntax errors as well.
		batch, err := ParseBatch(excess)
		require.ErrorIs(t, err, rabbitmq.ErrMalformed)
		require.ErrorContains(t, err, "body exceeds 16777216 bytes")
		require.Nil(t, batch)
	}
}

func TestUnknownOperationIsStillAnItemError(t *testing.T) {
	b, err := ParseBatch([]byte(`{"app":"docs-side-service","mime":"application/vnd.twake.docs",
		"items":[{"op":"unexpected","instance":"fixture.example.net","externalId":"doc","asOf":"2026-11-27T10:00:00Z"}]}`))
	require.NoError(t, err)
	require.Len(t, b.Items, 1)
	err = b.Items[0].check(b)
	require.ErrorContains(t, err, `unknown op "unexpected"`)
	require.NotErrorIs(t, err, rabbitmq.ErrMalformed)
}

func TestInvalidBatchFolderIsStillAnItemError(t *testing.T) {
	for _, op := range []Operation{OpRemove, OpTrash, OpRestore} {
		t.Run(string(op), func(t *testing.T) {
			batch, err := ParseBatch(mustJSON(t, Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: "Notes/Subfolder",
				Items: []BatchItem{{Op: op, Instance: "fixture.example.net", DocExternalID: "doc", AsOf: time.Now().UTC()}},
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
