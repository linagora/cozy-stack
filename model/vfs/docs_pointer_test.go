package vfs

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/stretchr/testify/require"
)

func TestPointerFileRecord(t *testing.T) {
	file := &FileDoc{
		Type:     consts.FileType,
		Metadata: Metadata{"externalId": "ordinary", "externalCopyOf": "ordinary-origin"},
		Pointer: &Pointer{
			ExternalID: "doc-id", Role: "editor", AsOf: time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC), CopyOf: "file-id",
		},
	}

	record, err := json.Marshal(file)
	require.NoError(t, err)
	var union DirOrFileDoc
	require.NoError(t, json.Unmarshal(record, &union))
	_, loaded := union.Refine()
	require.NotNil(t, loaded)
	require.Equal(t, file.Pointer, loaded.Pointer)
	require.Equal(t, file.Metadata, loaded.Metadata)

	clone := loaded.Clone().(*FileDoc)
	clone.Pointer.Role = "reader"
	require.Equal(t, "editor", loaded.Pointer.Role)

	copied, err := CreateFileDocCopy(loaded, consts.RootDirID, "copy.txt")
	require.NoError(t, err)
	require.Nil(t, copied.Pointer)
	require.Equal(t, file.Metadata, copied.Metadata)

	version := NewVersion(loaded)
	versionJSON, err := json.Marshal(version)
	require.NoError(t, err)
	require.NotContains(t, string(versionJSON), `"pointer"`)
	clone.Metadata = nil
	SetMetaFromVersion(clone, version)
	require.Equal(t, "reader", clone.Pointer.Role)
	require.Equal(t, file.Metadata, clone.Metadata)
}
