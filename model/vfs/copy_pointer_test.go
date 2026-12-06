package vfs

import (
	"github.com/cozy/cozy-stack/pkg/config/config"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A copy of a pointer named "X (copie).docs-note" is still a pointer: it keeps
// the mime of its source, as a rename does, else it is no pointer for the
// file events and the service never takes it in
func TestACopyOfAPointerKeepsItsMime(t *testing.T) {
	config.UseTestFile(t)
	pointer := &FileDoc{DocID: "p1", DocName: "Plan.docs-note", Mime: "application/vnd.twake.docs", Class: "files",
		Metadata: Metadata{MetadataExternalID: "doc-1"}}
	copied, err := CreateFileDocCopy(pointer, "", "Plan (copie).docs-note")
	require.NoError(t, err)
	assert.Equal(t, "application/vnd.twake.docs", copied.Mime)
	assert.Equal(t, "p1", copied.Metadata[MetadataExternalCopyOf])

	plain := &FileDoc{DocID: "f1", DocName: "report.txt", Mime: "text/plain"}
	other, err := CreateFileDocCopy(plain, "", "report.pdf")
	require.NoError(t, err)
	assert.Equal(t, "application/pdf", other.Mime, "a file that is no pointer takes the mime of its new name")
}
