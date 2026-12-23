package pointer

import (
	"errors"
	"testing"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/stretchr/testify/require"
)

func TestClassifyPersonalDocument(t *testing.T) {
	const mime = "application/vnd.twake.docs"
	live := func(id string) *vfs.FileDoc {
		return &vfs.FileDoc{DocID: id, Type: consts.FileType, Mime: mime, Pointer: &vfs.Pointer{ExternalID: "doc"}}
	}
	personal := personalObservation{live("owner"), ScopePersonal}
	drive := personalObservation{live("shared"), ScopeDrive}
	other := live("different")
	other.Pointer.ExternalID = "other"
	other.Metadata = vfs.Metadata{"externalCopyOf": "old", "externalId": "doc"}
	failure := errors.New("last page unavailable")
	for _, tc := range []struct {
		name     string
		evidence personalEvidence
		state    personalDocumentState
		id       string
	}{
		{"no evidence", personalEvidence{}, personalDocumentAmbiguous, ""},
		{"incomplete hit", personalEvidence{files: []personalObservation{personal}}, personalDocumentAmbiguous, ""},
		{"failed empty", personalEvidence{complete: true, err: failure}, personalDocumentAmbiguous, ""},
		{"failed after hit", personalEvidence{files: []personalObservation{personal}, complete: true, err: failure}, personalDocumentAmbiguous, ""},
		{"complete empty", personalEvidence{complete: true}, personalDocumentAbsent, ""},
		{"drive only", personalEvidence{files: []personalObservation{drive}, complete: true}, personalDocumentAbsent, ""},
		{"final ID overrides metadata", personalEvidence{files: []personalObservation{{other, ScopePersonal}}, complete: true}, personalDocumentAbsent, ""},
		{"personal beside drive", personalEvidence{files: []personalObservation{drive, personal}, complete: true}, personalDocumentExisting, "owner"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, id, err := classifyPersonalDocument(mime, "doc", tc.evidence)
			require.ErrorIs(t, err, tc.evidence.err)
			require.Equal(t, tc.state, state)
			require.Equal(t, tc.id, id)
		})
	}

	trash, restoring, copy := live("trash"), live("restoring"), live("copy")
	trash.Trashed = true
	restoring.RestorePath = "/Docs"
	copy.Pointer = &vfs.Pointer{CopyOf: "source", ExternalID: "source-doc"}
	legacy := &vfs.FileDoc{Type: consts.FileType, Mime: mime, Metadata: vfs.Metadata{"externalId": "doc"}}
	pending := &vfs.FileDoc{Type: consts.FileType, Mime: mime, Metadata: vfs.Metadata{"externalCopyOf": nil}}
	t.Run("resolved drive evidence does not block a personal match", func(t *testing.T) {
		rows := []personalObservation{personal, {copy, ScopeDrive}, {legacy, ScopeDrive}, {pending, ScopeDrive}}
		state, id, err := classifyPersonalDocument(mime, "doc", personalEvidence{files: rows, complete: true})
		require.NoError(t, err)
		require.Equal(t, personalDocumentExisting, state)
		require.Equal(t, "owner", id)
	})
	renamed := live("renamed")
	renamed.Mime = "text/plain"
	invalidType := live("invalid")
	invalidType.Type = consts.DirType
	missingIdentity := live("empty")
	missingIdentity.Pointer.ExternalID = ""
	for name, row := range map[string]personalObservation{
		"changed MIME":                   {renamed, ScopePersonal},
		"copy with unresolved placement": {copy, ""},
		"unreadable":                     {},
		"unknown placement":              {live("unknown"), ""},
		"missing ID":                     {live(""), ScopePersonal},
		"wrong type":                     {invalidType, ScopePersonal},
		"empty identity":                 {missingIdentity, ScopePersonal},
		"trash":                          {trash, ScopePersonal},
		"restore":                        {restoring, ScopePersonal},
		"copy":                           {copy, ScopePersonal},
		"legacy":                         {legacy, ScopePersonal},
		"legacy copy":                    {pending, ScopePersonal},
	} {
		t.Run(name, func(t *testing.T) {
			for _, rows := range [][]personalObservation{{row}, {row, personal}, {personal, row}} {
				state, id, err := classifyPersonalDocument(mime, "doc", personalEvidence{files: rows, complete: true})
				require.NoError(t, err)
				require.Equal(t, personalDocumentAmbiguous, state)
				require.Empty(t, id)
			}
		})
	}
	t.Run("multiple personal files", func(t *testing.T) {
		rows := []personalObservation{personal, {live("second"), ScopePersonal}}
		state, id, err := classifyPersonalDocument(mime, "doc", personalEvidence{files: rows, complete: true})
		require.NoError(t, err)
		require.Equal(t, personalDocumentAmbiguous, state)
		require.Empty(t, id)
	})
}
