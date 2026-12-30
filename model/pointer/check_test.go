package pointer

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Malformed items that reach the check of an item

func checkedEnsure(folder string, asOf time.Time, fallback *FallbackDestination) error {
	b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: folder}
	it := &BatchItem{Op: OpEnsure, Instance: "bob.example.net", DocExternalID: "0b85f827", Name: "Plan.docs-note", AsOf: asOf, FallbackDestination: fallback}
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
		assert.Error(t, checkedEnsure("Docs", asOf, &FallbackDestination{Instance: "alice.example.net", Folder: fb}), "fallback folder %q", fb)
	}
	assert.NoError(t, checkedEnsure("Docs", asOf, nil))
	assert.NoError(t, checkedEnsure("Docs", asOf, &FallbackDestination{Instance: "alice.example.net", Folder: "Docs"}))
	for _, padded := range []string{" Docs", "Docs ", "Docs\n", "/Docs/"} {
		assert.Error(t, checkedEnsure(padded, asOf, nil), "folder %q, used as it is", padded)
	}
}

func TestFolderKeepsStricterCharacterRulesThanFileNames(t *testing.T) {
	asOf := time.Now().UTC()
	for _, name := range []string{"Notes\xff", "Notes\tFolder", "Notes\u200bFolder"} {
		assert.ErrorContains(t, checkedEnsure(name, asOf, nil), "invalid folder", "%+q", name)
		assert.ErrorContains(t, checkedEnsure("Docs", asOf, &FallbackDestination{Instance: "fixture.example.net", Folder: name}), "invalid fallback folder", "%+q", name)
	}
	assert.NoError(t, checkedEnsure("Café", asOf, &FallbackDestination{Instance: "fixture.example.net", Folder: "文書"}))
}

// The folder checked is the one the pointers go to, and so is the fallback's
func TestTheFolderCheckedIsTheOneUsed(t *testing.T) {
	asOf := time.Now().UTC().Add(-time.Minute).Format(time.RFC3339)
	for _, folder := range []string{"Docs", "/Docs/", " Docs ", "Docs /", "/ Docs", "/ /Docs", "Docs\n/", " / Docs / \t/ "} {
		body, err := json.Marshal(map[string]any{
			"app": "docs-side-service", "mime": "application/vnd.twake.docs", "folder": folder,
			"items": []any{map[string]any{
				"op": OpEnsure, "instance": "bob.example.net", "externalId": "0b85f827", "name": "Plan.docs-note", "asOf": asOf,
				"dirId": "b6108553", "member": "alice.example.net", "fallback": map[string]any{"instance": "personal.example.net", "folder": folder},
			}},
		})
		require.NoError(t, err)
		b, err := ParseBatch(body)
		require.NoError(t, err)
		require.NoError(t, b.Items[0].check(b), "folder %q", folder)
		assert.Equal(t, "Docs", b.Folder, "folder %q", folder)
		require.NotNil(t, b.Items[0].FallbackDestination, "folder %q", folder)
		assert.Equal(t, "personal.example.net", b.Items[0].FallbackDestination.Instance)
		assert.Equal(t, "Docs", b.Items[0].FallbackDestination.Folder, "fallback folder %q", folder)
		assert.Equal(t, "alice.example.net", b.Items[0].MemberHost)
	}
}

func TestAsOfAllowsFiveMinutesOfClockSkew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		limit := time.Now().Add(5 * time.Minute)
		assert.NoError(t, checkedEnsure("Docs", limit, nil))
		assert.ErrorContains(t, checkedEnsure("Docs", limit.Add(time.Nanosecond), nil), "ahead of the clock")
		far := time.Date(9999, time.December, 31, 23, 59, 59, 0, time.UTC)
		assert.ErrorContains(t, checkedEnsure("Docs", far, nil), "ahead of the clock")
	})
}

func TestAsOfChecksTheYearAfterConvertingToUTC(t *testing.T) {
	for _, stamp := range []string{"0001-01-01T00:59:59+01:00", "9999-12-31T23:59:59-01:00"} {
		asOf, err := time.Parse(time.RFC3339, stamp)
		require.NoError(t, err)
		assert.ErrorContains(t, checkedEnsure("Docs", asOf, nil), "out of range", stamp)
	}
	asOf, err := time.Parse(time.RFC3339, "0000-12-31T23:30:01-01:00")
	require.NoError(t, err)
	assert.NoError(t, checkedEnsure("Docs", asOf, nil), "year 1 after converting to UTC")
}

func TestEnsureAndSyncWantedUseVFSNameSyntax(t *testing.T) {
	b := &Batch{Folder: "Docs"}
	for _, tc := range []struct {
		label, name string
		valid       bool
	}{
		{label: "empty", name: ""},
		{label: "current dir", name: "."},
		{label: "parent dir", name: ".."},
		{label: "separator", name: "a/b"},
		{label: "null", name: "a\x00b"},
		{label: "line feed", name: "a\nb"},
		{label: "carriage return", name: "a\rb"},
		{label: "ordinary", name: "  Café plan.docs-note  ", valid: true},
	} {
		t.Run(tc.label, func(t *testing.T) {
			ensure := BatchItem{Op: OpEnsure, Instance: "fixture.example.net", DocExternalID: "doc", Name: tc.name, AsOf: time.Now().UTC()}
			sync := BatchItem{Op: OpSync, Instance: ensure.Instance, Scope: ScopePersonal, AsOf: ensure.AsOf,
				Wanted: []Wanted{{DocExternalID: "doc", Name: tc.name}}}
			ensureErr, syncErr := ensure.check(b), sync.check(b)
			if tc.valid {
				require.NoError(t, ensureErr)
				require.NoError(t, syncErr)
				require.Equal(t, "Café plan.docs-note", ensure.Name)
				require.Equal(t, "Café plan.docs-note", sync.Wanted[0].Name)
			} else {
				require.ErrorContains(t, ensureErr, "invalid name")
				require.ErrorContains(t, syncErr, "invalid wanted")
			}
		})
	}
}

func TestFallbackInstanceIsTrimmedButNotRequiredBeforeUse(t *testing.T) {
	for input, want := range map[string]string{"  alice.example.net\t": "alice.example.net", " \t ": "", "": ""} {
		fallback := &FallbackDestination{Instance: input, Folder: "Notes"}
		require.NoError(t, checkedEnsure("Docs", time.Now().UTC(), fallback))
		require.Equal(t, want, fallback.Instance)
	}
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

func TestSyncLogsOneSummaryForDuplicateWantedEntries(t *testing.T) {
	oldHooks := logrus.StandardLogger().ReplaceHooks(make(logrus.LevelHooks))
	t.Cleanup(func() { logrus.StandardLogger().ReplaceHooks(oldHooks) })
	logs := logtest.NewGlobal()
	const domain = "duplicate-logging.example.net"
	first := Wanted{DocExternalID: "fixture-one", Name: "First.docs-note"}
	second := Wanted{DocExternalID: "fixture-two", Name: "Second.docs-note"}
	dupFirst := Wanted{DocExternalID: " fixture-one ", Name: "Ignored.docs-note"}
	dupSecond := Wanted{DocExternalID: "fixture-two", Name: "Also ignored.docs-note"}
	for _, tc := range []struct {
		name     string
		wanted   []Wanted
		rejected bool
		warns    bool
	}{
		{"duplicates", []Wanted{first, dupFirst, second, dupSecond}, false, true},
		{"no duplicates", []Wanted{first, second}, false, false},
		{"rejected after duplicate", []Wanted{first, dupFirst, {DocExternalID: "invalid-name", Name: ""}}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs.Reset()
			item := &BatchItem{Op: OpSync, Instance: domain, Scope: ScopePersonal, AsOf: time.Now().UTC(), Wanted: tc.wanted}
			err := item.check(&Batch{Folder: "Docs"})
			if tc.rejected {
				require.ErrorContains(t, err, "invalid wanted")
			} else {
				require.NoError(t, err)
				require.Equal(t, []Wanted{first, second}, item.Wanted)
			}
			var warnings []string
			for _, entry := range logs.AllEntries() {
				if entry.Level == logrus.WarnLevel && entry.Data["domain"] == domain {
					warnings = append(warnings, entry.Message)
				}
			}
			if !tc.warns {
				require.Empty(t, warnings)
				return
			}
			require.Len(t, warnings, 1)
			require.Contains(t, warnings[0], "2 duplicate wanted entries")
			require.NotContains(t, warnings[0], first.DocExternalID)
			require.NotContains(t, warnings[0], second.DocExternalID)
		})
	}
}

func TestSyncValidatesWantedNamesBeforeDeduplicating(t *testing.T) {
	it := BatchItem{Op: OpSync, Instance: "fixture.example.net", Scope: ScopePersonal, AsOf: time.Now().UTC(), Wanted: []Wanted{
		{DocExternalID: "doc", Name: "Note.docs-note"}, {DocExternalID: "doc", Name: "a\nb"},
	}}
	require.ErrorContains(t, it.check(&Batch{Folder: "Docs"}), "invalid wanted")
}

func TestSyncAcceptsExactlyMaxWanted(t *testing.T) {
	wanted := make([]Wanted, MaxWanted)
	for i := range wanted {
		wanted[i] = Wanted{DocExternalID: strconv.Itoa(i), Name: "Note.docs-note"}
	}
	it := BatchItem{Op: OpSync, Instance: "fixture.example.net", Scope: ScopePersonal, AsOf: time.Now().UTC(), Wanted: wanted}
	require.NoError(t, it.check(&Batch{Folder: "Docs"}))
	require.Len(t, it.Wanted, MaxWanted)
}

func TestItemCheckRejectsInvalidCommands(t *testing.T) {
	for _, tc := range []struct {
		label, message string
		change         func(*Batch, *BatchItem)
	}{
		{"missing instance", "missing instance", func(_ *Batch, it *BatchItem) { it.Instance = " \t" }},
		{"missing ID", "missing externalId", func(_ *Batch, it *BatchItem) { it.DocExternalID = " " }},
		{"reserved file ID", "invalid fileId", func(_ *Batch, it *BatchItem) { it.FileID = " \t_design/x " }},
		{"reserved directory ID", "invalid dirId", func(_ *Batch, it *BatchItem) { it.DirID = " \t_design/x " }},
		{"missing time", "missing asOf", func(_ *Batch, it *BatchItem) { it.AsOf = time.Time{} }},
		{"unknown op", "unknown op", func(_ *Batch, it *BatchItem) { it.Op = "unexpected" }},
		{"unknown scope", "unknown scope", func(_ *Batch, it *BatchItem) { it.Scope = "unexpected" }},
		{"sync without scope", "unknown scope", func(_ *Batch, it *BatchItem) { it.Op = OpSync }},
		{"sync with drive scope", "unknown scope", func(_ *Batch, it *BatchItem) { it.Op = OpSync; it.Scope = ScopeDrive }},
		{"too many wanted entries", "10001 wanted, at most 10000", func(_ *Batch, it *BatchItem) {
			it.Op, it.Scope, it.Wanted = OpSync, ScopePersonal, make([]Wanted, MaxWanted+1)
		}},
		{"wanted without ID", "invalid wanted", func(_ *Batch, it *BatchItem) {
			it.Op, it.Scope, it.Wanted = OpSync, ScopePersonal, []Wanted{{DocExternalID: " ", Name: "Note.docs-note"}}
		}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			b := Batch{Folder: "Docs"}
			it := BatchItem{Op: OpEnsure, Instance: "fixture.example.net", DocExternalID: "doc", Name: "Note.docs-note", AsOf: time.Now().UTC()}
			tc.change(&b, &it)
			require.ErrorContains(t, it.check(&b), tc.message)
		})
	}
}

func TestNoCommandRequiresTheBatchFolder(t *testing.T) {
	ensure := BatchItem{Op: OpEnsure, Instance: "fixture.example.net", DocExternalID: "doc", Name: "Note.docs-note", AsOf: time.Now().UTC()}
	require.NoError(t, ensure.check(&Batch{}))
	sync := BatchItem{Op: OpSync, Scope: ScopePersonal, Instance: "fixture.example.net", AsOf: time.Now().UTC()}
	require.NoError(t, sync.check(&Batch{}))
}

func TestEnsureWithDirIDDoesNotRequireBatchFolder(t *testing.T) {
	it := BatchItem{Op: OpEnsure, Instance: "fixture.example.net", DocExternalID: "doc", Name: "Note.docs-note", DirID: " folder-id ", AsOf: time.Now().UTC()}
	require.NoError(t, it.check(&Batch{}))
	require.Equal(t, "folder-id", it.DirID)
}

// The batch is shared by the instances applied in parallel: check never writes it
func TestCheckLeavesTheBatchAlone(t *testing.T) {
	for _, folder := range []string{"Docs", "/Docs/"} {
		b := &Batch{App: "docs-side-service", Mime: "application/vnd.twake.docs", Folder: folder}
		it := &BatchItem{Op: OpEnsure, Instance: "bob.example.net", DocExternalID: "0b85f827", Name: "Plan.docs-note", AsOf: time.Now().UTC()}
		_ = it.check(b)
		assert.Equal(t, folder, b.Folder)
	}
}
