package pointer

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Malformed items that reach the check of an item

func checkedEnsure(folder string, asOf time.Time, fallback *Fallback) error {
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: folder}
	it := &BatchItem{Op: OpEnsure, Instance: "bob.example.net", ExternalID: "0b85f827", Name: "Plan.docs-note", AsOf: asOf, Fallback: fallback}
	if fallback != nil {
		it.DirID, it.MemberHost = "b6108553", "alice.example.net"
	}
	return it.check(b)
}

// The folder of a batch, and the one of a fallback, is one name under the root
func TestTheFolderOfABatchIsOneNameUnderTheRoot(t *testing.T) {
	asOf := time.Now().UTC().Add(-time.Minute)
	for _, folder := range []string{"Docs/Sub", ".", "..", "Docs/..", ".cozy_trash", "/.cozy_trash", ".cozy_apps", "Docs\x00"} {
		assert.Error(t, checkedEnsure(folder, asOf, nil), "folder %q", folder)
	}
	for _, fb := range []string{"", ".", "Docs/..", "/.cozy_trash"} {
		assert.Error(t, checkedEnsure("Docs", asOf, &Fallback{Instance: "alice.example.net", Folder: fb}), "fallback folder %q", fb)
	}
	assert.NoError(t, checkedEnsure("Docs", asOf, nil))
	assert.NoError(t, checkedEnsure("Docs", asOf, &Fallback{Instance: "alice.example.net", Folder: "Docs"}))
	for _, padded := range []string{" Docs", "Docs ", "Docs\n", "/Docs/"} {
		assert.Error(t, checkedEnsure(padded, asOf, nil), "folder %q, used as it is", padded)
	}
}

// The folder checked is the one the pointers go to, and so is the fallback's
func TestTheFolderCheckedIsTheOneUsed(t *testing.T) {
	asOf := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	for _, folder := range []string{"Docs", "/Docs/", " Docs ", "Docs /", "/ Docs", "/ /Docs", "Docs\n/", " / Docs / \t/ "} {
		body, err := json.Marshal(map[string]any{
			"app": "docs-side-service", "mime": "application/vnd.twake.docs", "folder": folder,
			"items": []any{map[string]any{
				"op": OpEnsure, "instance": "bob.example.net", "externalId": "0b85f827", "name": "Plan.docs-note", "asOf": asOf,
				"dirId": "b6108553", "member": "alice.example.net", "fallback": map[string]any{"instance": "alice.example.net", "folder": folder},
			}},
		})
		require.NoError(t, err)
		b, err := ParseBatch(body)
		require.NoError(t, err)
		require.NoError(t, b.Items[0].check(b), "folder %q", folder)
		assert.Equal(t, "Docs", b.Folder, "folder %q", folder)
		assert.Equal(t, "Docs", b.Items[0].Fallback.Folder, "fallback folder %q", folder)
		assert.Equal(t, "alice.example.net", b.Items[0].MemberHost)
	}
}

// An asOf is a read time of the service: never far ahead of the
// clock, and always one the stack can write and read back
func TestAnAsOfIsARecentReadTime(t *testing.T) {
	now := time.Now().UTC()
	far, err := time.Parse(time.RFC3339, "9999-12-31T23:59:59Z")
	require.NoError(t, err)
	beyond, err := time.Parse(time.RFC3339, "9999-12-31T23:59:59-01:00")
	require.NoError(t, err)
	before, err := time.Parse(time.RFC3339Nano, "0000-01-01T00:59:59.999999999+01:00")
	require.NoError(t, err)
	for name, asOf := range map[string]time.Time{"year 9999": far, "year 10000 in UTC": beyond, "before year 0": before, "an hour ahead": now.Add(time.Hour)} {
		assert.Error(t, checkedEnsure("Docs", asOf, nil), name)
	}
	assert.NoError(t, checkedEnsure("Docs", now.Add(time.Minute), nil), "a skew of a minute between the clocks")
}

// A sync wants each document once, its first entry kept
func TestASyncWantsEachDocumentOnce(t *testing.T) {
	for _, ids := range [][2]string{{"X", "X"}, {" X", "X"}} {
		body := []byte(`{"app":"docs-side-service","mime":"application/vnd.twake.docs","folder":"Docs",
			"items":[{"op":"sync","instance":"bob.example.net","scope":"personal","asOf":"` + time.Now().UTC().Format(time.RFC3339) + `",
			"wanted":[{"externalId":"` + ids[0] + `","name":"First.docs-note"},{"externalId":"` + ids[1] + `","name":"Second.docs-note"}]}]}`)
		b, err := ParseBatch(body)
		require.NoError(t, err)
		require.NoError(t, b.Items[0].check(b), "%q twice", strings.Join(ids[:], ","))
		require.Len(t, b.Items[0].Wanted, 1)
		assert.Equal(t, "First.docs-note", b.Items[0].Wanted[0].Name)
	}
}

// The batch is shared by the instances applied in parallel: check never writes it
func TestCheckLeavesTheBatchAlone(t *testing.T) {
	for _, folder := range []string{"Docs", "/Docs/"} {
		b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: folder}
		it := &BatchItem{Op: OpEnsure, Instance: "bob.example.net", ExternalID: "0b85f827", Name: "Plan.docs-note", AsOf: time.Now().UTC()}
		_ = it.check(b)
		assert.Equal(t, folder, b.Folder)
	}
}
