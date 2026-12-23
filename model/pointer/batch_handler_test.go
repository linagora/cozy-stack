package pointer

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
	"github.com/stretchr/testify/require"
)

func TestHandlePersonalEnsureBatchRejectsMalformedEnvelope(t *testing.T) {
	body := []byte(`{"app":"docs","items":[{"instance":"one.test"}]}`)
	target := personalEnsureTarget{instance: "one.test", document: "doc", app: "docs", mime: "application/x-docs"}
	err := handlePersonalEnsureBatch(body, target, func(*Batch, *BatchItem) error {
		t.Error("applied an item from a malformed batch")
		return nil
	})
	require.ErrorIs(t, err, rabbitmq.ErrMalformed)
}

func TestHandlePersonalEnsureBatchItemFailures(t *testing.T) {
	body := []byte(`{
		"app":" docs ", "mime":"application/x-docs", "folder":"Docs",
		"items":[
			{"op":"ensure","instance":"one.test","externalId":"doc","role":"owner","trashed":false,"name":"before","asOf":"2026-01-01T00:00:00Z"},
			{"op":"ensure","instance":"one.test","externalId":"doc","role":"owner","trashed":false,"name":"try","asOf":"2026-01-01T00:00:00Z"},
			{"op":"ensure","instance":"one.test","externalId":"doc","role":"owner","trashed":false,"name":"Private/filename","asOf":"2026-01-01T00:00:00Z"},
			{"op":"ensure","instance":"one.test","externalId":"doc","role":"owner","trashed":false,"name":"refused","asOf":"2026-01-01T00:00:00Z"},
			{"op":"ensure","instance":"one.test","externalId":"doc","role":"owner","trashed":false,"name":" after ","asOf":"2026-01-01T00:00:00Z"}
		]
	}`)
	target := personalEnsureTarget{instance: "one.test", document: "doc", app: "docs", mime: "application/x-docs"}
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
			err := handlePersonalEnsureBatch(body, target, func(b *Batch, it *BatchItem) error {
				if b.App != "docs" || it.Instance != "one.test" || it.DocExternalID != "doc" {
					t.Errorf("applier received an unexpected target: %q, %q, %q", b.App, it.Instance, it.DocExternalID)
				}
				attempted = append(attempted, it.Name)
				warningsBeforeApply = append(warningsBeforeApply, len(logs.AllEntries()))
				switch it.Name {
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

func TestHandlePersonalEnsureBatchChecksWholeScopeBeforeApplying(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*personalEnsureTarget, *Batch)
	}{
		{name: "in scope"},
		{"no trusted target", func(target *personalEnsureTarget, _ *Batch) { *target = personalEnsureTarget{} }},
		{"wrong app", func(_ *personalEnsureTarget, b *Batch) { b.App = "other-app" }},
		{"wrong MIME", func(_ *personalEnsureTarget, b *Batch) { b.Mime = "application/x-other" }},
		{"last item on another instance", func(_ *personalEnsureTarget, b *Batch) { b.Items[1].Instance = "other.test" }},
		{"last item has a padded instance", func(_ *personalEnsureTarget, b *Batch) { b.Items[1].Instance = " one.test " }},
		{"last item names another document", func(_ *personalEnsureTarget, b *Batch) { b.Items[1].DocExternalID = "other-doc" }},
		{"last item has a padded document ID", func(_ *personalEnsureTarget, b *Batch) { b.Items[1].DocExternalID = " doc " }},
		{"last item removes", func(_ *personalEnsureTarget, b *Batch) { b.Items[1].Op = OpRemove }},
		{"last item trashes", func(_ *personalEnsureTarget, b *Batch) { b.Items[1].Op = OpTrash }},
		{"last item restores", func(_ *personalEnsureTarget, b *Batch) { b.Items[1].Op = OpRestore }},
		{"last item syncs", func(_ *personalEnsureTarget, b *Batch) { b.Items[1].Op = OpSync }},
		{"last item has unknown operation", func(_ *personalEnsureTarget, b *Batch) { b.Items[1].Op = "unknown" }},
		{"last item names a directory", func(_ *personalEnsureTarget, b *Batch) { b.Items[1].DirID = "dir-id" }},
		{"last item names a file", func(_ *personalEnsureTarget, b *Batch) { b.Items[1].FileID = "file-id" }},
		{"last item names a member", func(_ *personalEnsureTarget, b *Batch) { b.Items[1].MemberHost = "member.test" }},
		{"last item names a fallback", func(_ *personalEnsureTarget, b *Batch) {
			b.Items[1].FallbackDestination = &FallbackDestination{Instance: "other.test", Folder: "Other"}
		}},
		{"last item names explicit scope", func(_ *personalEnsureTarget, b *Batch) { b.Items[1].Scope = ScopePersonal }},
		{"last item updates only", func(_ *personalEnsureTarget, b *Batch) { b.Items[1].OnlyIfExists = true }},
		{"last item carries placement proof", func(_ *personalEnsureTarget, b *Batch) { b.Items[1].Proof = "proof" }},
		{"last item carries wanted state", func(_ *personalEnsureTarget, b *Batch) {
			b.Items[1].Wanted = []Wanted{{DocExternalID: "other-doc", Name: "Other"}}
		}},
		{"last item requests a different role", func(_ *personalEnsureTarget, b *Batch) { b.Items[1].Role = "editor" }},
		{"last item requests trash", func(_ *personalEnsureTarget, b *Batch) { b.Items[1].Trashed = new(true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := personalEnsureTarget{instance: "one.test", document: "doc", app: "docs", mime: "application/x-docs"}
			first := BatchItem{
				Op: OpEnsure, Instance: "one.test", DocExternalID: "doc", Role: "owner", Name: "First",
				Trashed: new(false), AsOf: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
			}
			last := first
			last.Name = "Last"
			batch := Batch{App: "docs", Mime: "application/x-docs", Folder: "Docs", Items: []BatchItem{first, last}}
			if tc.change != nil {
				tc.change(&target, &batch)
			}
			body, err := json.Marshal(batch)
			require.NoError(t, err)

			// The test applier changes observable state on every application.
			var names []string
			err = handlePersonalEnsureBatch(body, target, func(_ *Batch, it *BatchItem) error {
				names = append(names, it.Name)
				return nil
			})
			if tc.change == nil {
				require.NoError(t, err)
				require.Equal(t, []string{"First", "Last"}, names)
			} else {
				require.ErrorIs(t, err, errOutsidePersonalEnsureScope)
				require.Empty(t, names)
			}
		})
	}
}
