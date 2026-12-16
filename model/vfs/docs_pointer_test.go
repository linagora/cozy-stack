package vfs

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/stretchr/testify/require"
)

func TestDocsPointerFileRecord(t *testing.T) {
	file := &FileDoc{
		Type:     consts.FileType,
		Metadata: Metadata{"externalId": "ordinary", "externalCopyOf": "ordinary-origin"},
		DocsPointer: &DocsPointerMetadata{
			ExternalID: "doc-id", Role: "editor", AsOf: time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC), CopyOf: "file-id",
		},
	}

	record, err := json.Marshal(file)
	require.NoError(t, err)
	var union DirOrFileDoc
	require.NoError(t, json.Unmarshal(record, &union))
	_, loaded := union.Refine()
	require.NotNil(t, loaded)
	require.Equal(t, file.DocsPointer, loaded.DocsPointer)
	require.Equal(t, file.Metadata, loaded.Metadata)

	clone := loaded.Clone().(*FileDoc)
	clone.DocsPointer.Role = "reader"
	require.Equal(t, "editor", loaded.DocsPointer.Role)

	copy, err := CreateFileDocCopy(loaded, consts.RootDirID, "copy.txt")
	require.NoError(t, err)
	require.Nil(t, copy.DocsPointer)
	require.Equal(t, file.Metadata, copy.Metadata)

	version := NewVersion(loaded)
	versionJSON, err := json.Marshal(version)
	require.NoError(t, err)
	require.NotContains(t, string(versionJSON), `"docs_pointer"`)
	clone.Metadata = nil
	SetMetaFromVersion(clone, version)
	require.Equal(t, "reader", clone.DocsPointer.Role)
	require.Equal(t, file.Metadata, clone.Metadata)
}
