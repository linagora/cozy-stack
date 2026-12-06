// Package driveevents publishes on RabbitMQ what happens to the files that
// point to a document of another app, and to the members and links of the
// sharings, as CloudEvents on the activity exchange. Each event is carried by
// a job: the job system is the outbox, and a job keeps the id of its event
// across retries, so a consumer can drop the duplicates.
package driveevents

import (
	"slices"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
)

// ExternalIDKey is the metadata key that makes a file a pointer to a document
// of another app. Only those files have events: the bus is not flooded by
// every upload.
const ExternalIDKey = "externalId"

// ExternalRoleKey is the metadata key of the role of the owner of the instance
// on the external document.
const ExternalRoleKey = "externalRole"

// IsPointer tells if a file points to a document of another app: an
// externalId, and the mime of a pointer.
func IsPointer(doc *vfs.FileDoc) bool {
	if doc == nil || doc.Metadata == nil {
		return false
	}
	id, _ := doc.Metadata[ExternalIDKey].(string)
	return id != "" && IsPointerMime(doc.Mime)
}

// commonMimes are the mimes a file gets from a common extension, or from no
// mime at all: a pointer never has one of them, whatever the list says.
var commonMimes = map[string]bool{"": true, "application/octet-stream": true, "text/plain": true, "application/pdf": true}

// pointerMimes gives the mimes of pointer files of the config, replaced by the tests.
var pointerMimes = func() []string {
	if c := config.GetConfig(); config.PointerPreview() {
		return c.PointerMimes
	}
	return nil
}

// IsPointerMime tells if a mime is one of the pointer files of the config.
func IsPointerMime(mime string) bool {
	if commonMimes[mime] {
		return false
	}
	// Closed by default: without the list, no file is a pointer
	return slices.Contains(pointerMimes(), mime)
}
