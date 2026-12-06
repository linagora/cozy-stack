package driveevents

import (
	"testing"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/stretchr/testify/assert"
)

// A file is a pointer only with a mime the config declares: without the list,
// none is
func TestOnlyADeclaredPointerMimeMakesAPointer(t *testing.T) {
	meta := vfs.Metadata{ExternalIDKey: "doc-1"}
	pointer := &vfs.FileDoc{DocName: "Plan.docs-note", Mime: "application/vnd.twake.docs", Metadata: meta}
	invented := &vfs.FileDoc{DocName: "x.bin", Mime: "application/x-invented", Metadata: meta}
	prev := pointerMimes
	t.Cleanup(func() { pointerMimes = prev })

	pointerMimes = func() []string { return nil }
	assert.False(t, IsPointer(pointer), "no list, no pointer")
	assert.False(t, IsPointer(invented), "no list, no pointer")

	pointerMimes = func() []string { return []string{"application/vnd.twake.docs"} }
	for _, mime := range []string{"application/pdf", "text/plain", "application/octet-stream", ""} {
		doc := &vfs.FileDoc{DocName: "Plan.docs-note", Mime: mime, Metadata: meta}
		assert.False(t, IsPointer(doc), "mime %q", mime)
	}
	assert.False(t, IsPointer(invented), "a mime the list does not have")
	assert.True(t, IsPointer(pointer))
	other := &vfs.FileDoc{DocName: "Plan.sheet", Mime: "application/vnd.other.sheet", Metadata: meta}
	assert.False(t, IsPointer(other), "a mime the list does not have")
}
