package middlewares

import (
	"crypto/sha256"
	"fmt"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/pkg/realtime"
	"github.com/labstack/echo/v4"
)

const docsPointerMIME = "application/vnd.twake.docs"
const docsPointerCaptureLimit = 1000

// DocsPointerCapture is a write-scoped VFS prefixer. Use it only for selected
// local Drive gestures, never for Docs commands, replication or maintenance.
// No handler installs it yet. It does not publish or authorize delivery.
// The capture and its associated indexer must stay in the request goroutine.
type DocsPointerCapture struct {
	*instance.Instance
	actor  string
	orgID  string
	writes []docsPointerWrite
}

// NewDocsPointerCapture snapshots attribution and the source organization before observing any VFS writes.
// A nil capture means no organization instance context is available for routing.
func NewDocsPointerCapture(c echo.Context) *DocsPointerCapture {
	inst, ok := GetInstanceSafe(c)
	if !ok || inst == nil || inst.OrgID == "" || inst.Domain == "" {
		return nil
	}
	_, actor := RequestAttribution(c)
	return &DocsPointerCapture{Instance: inst, actor: actor, orgID: inst.OrgID}
}

type docsPointerWrite struct {
	kind string
	at   time.Time
	data docsPointerData
}

type docsPointerData struct {
	ID         string `json:"id"`
	Revision   string `json:"rev"`
	Instance   string `json:"instance"`
	ExternalID string `json:"external_id"`
	Name       string `json:"name"`
	DirID      string `json:"dir_id"`
	Trashed    bool   `json:"trashed"`
}

func isSettledDocsPointer(file *vfs.FileDoc) bool {
	return file != nil && file.Mime == docsPointerMIME && file.Pointer != nil &&
		file.Pointer.ExternalID != "" && file.Pointer.CopyOf == ""
}

// ObserveCommittedWrite receives the acknowledged CouchDB revision, including
// the tombstone for a delete. Only snapshot scalars here, under the VFS lock.
func (c *DocsPointerCapture) ObserveCommittedWrite(verb string, doc, oldDoc couchdb.Doc) {
	file, _ := doc.(*vfs.FileDoc)
	if !isSettledDocsPointer(file) || file.ID() == "" || file.Rev() == "" {
		return
	}
	var kind string
	switch verb {
	case realtime.EventCreate:
		if file.Trashed {
			return
		}
		kind = "created"
	case realtime.EventDelete:
		kind = "destroyed"
	case realtime.EventUpdate:
		old, _ := oldDoc.(*vfs.FileDoc)
		if !isSettledDocsPointer(old) || old.ID() != file.ID() || old.Pointer.ExternalID != file.Pointer.ExternalID {
			return
		}
		switch {
		case !old.Trashed && file.Trashed:
			kind = "trashed"
		case old.Trashed && !file.Trashed:
			kind = "restored"
		case !file.Trashed && old.DirID == file.DirID && old.DocName != file.DocName:
			kind = "updated"
		default:
			// Folder moves and copies need independently verified source and destination.
			return
		}
	default:
		return
	}
	// Never return a seemingly complete prefix of an overflowing operation.
	if len(c.writes) <= docsPointerCaptureLimit {
		c.writes = append(c.writes, docsPointerWrite{kind, time.Now().UTC(), docsPointerData{
			ID: file.ID(), Revision: file.Rev(), Instance: c.Domain,
			ExternalID: file.Pointer.ExternalID, Name: file.DocName, DirID: file.DirID, Trashed: file.Trashed,
		}})
	}
}

// Events returns the captured projection for an explicitly authorized delivery
// step outside the VFS lock. The bool only reports whether the capture stayed
// within its size bound. A committed write with a lost reply may be absent.
func (c *DocsPointerCapture) Events() ([]rabbitmq.CloudEvent, bool) {
	if len(c.writes) > docsPointerCaptureLimit {
		return nil, false
	}
	events := make([]rabbitmq.CloudEvent, 0, len(c.writes))
	for _, write := range c.writes {
		data := write.data
		key := fmt.Sprintf("%q/%q/%q/%q", data.Instance, data.ID, data.Revision, write.kind)
		events = append(events, rabbitmq.CloudEvent{
			ID: fmt.Sprintf("%x", sha256.Sum256([]byte(key))), Type: "com.twake.drive.file." + write.kind + ".v1",
			Time: write.at, TwakeOrg: c.orgID, TwakeActor: c.actor, Data: data,
		})
	}
	return events, true
}
