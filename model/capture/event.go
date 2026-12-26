// Package capture tells once what people do on files and folders, as events
// that other packages consume. See docs/adr/019-adr-drive-activity-capture.md.
package capture

import (
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
)

// Action is what is done on an item.
type Action string

const (
	// Created is for a file or a folder that appears: an upload, a copy, a new
	// note, a new folder.
	Created Action = "created"
	// Updated is for a file whose content changes.
	Updated Action = "updated"
	// Renamed is for a pointer file whose name changes within its folder.
	Renamed Action = "renamed"
	// Trashed is for a file or a folder moved to the trash.
	Trashed Action = "trashed"
	// Restored is for a file or a folder taken out of the trash.
	Restored Action = "restored"
	// Moved is for a pointer file moved to another folder, of the instance or
	// from another instance of the stack.
	Moved Action = "moved"
)

// Item is the file or the folder of an event, as it was at that time.
type Item struct {
	ID string
	// Type is consts.FileType or consts.DirType.
	Type string
	Name string
	// DirID is the identifier of the parent folder.
	DirID string
	// Mime and Class are empty for a folder.
	Mime  string
	Class string
	// Pointer is the server-owned identity of a pointer file, nil otherwise.
	Pointer *vfs.Pointer
	// UpdatedAt is the time of the write, from the cozyMetadata of the
	// document: it follows the order of the writes, the time of the event does
	// not.
	UpdatedAt time.Time
	// Instance is the domain of the instance that held the item, when it is
	// not the one of the event: a file moved from another instance.
	Instance string
}

// Event is one action of one actor on one item.
type Event struct {
	Action Action
	Item   Item
	// Before is the item as it was before a rename or a move, nil for the
	// other actions.
	Before *Item
	Origin
	Time time.Time
}

// Origin says who acts, and through what.
type Origin struct {
	Actor Actor
	Via   Via
}

// Actor is the person, or the application, that acts.
type Actor struct {
	// Name is the name the owner of a sharing gives to the member, or else the
	// public name. It is empty for an anonymous actor and for the owner of the
	// instance.
	Name string
	// Email is known for the members of a sharing only.
	Email string
	// Domain is the domain of the actor's instance, when they have one.
	Domain string
	// Anonymous tells that nobody is named: the visitor of a public link, or
	// the holder of a preview code who has not accepted the sharing.
	Anonymous bool
	// Owner tells that the actor is the owner of the instance that holds the
	// file or the folder.
	Owner bool
	// Service tells that the token of the request stands for no person: an
	// app without a session, a konnector, an OAuth client of a service. The
	// other fields still say whose token it is.
	Service bool
}

// Via is what the action goes through. It is empty when the owner of the
// instance acts with one of their own tokens.
type Via struct {
	Type ViaType
	// ID is the identifier of the sharing, or of the permission document of
	// the link.
	ID string
}

// ViaType is the kind of thing an action goes through.
type ViaType string

const (
	// ViaSharing is for a sharing, shared drives included.
	ViaSharing ViaType = "sharing"
	// ViaLink is for a public link.
	ViaLink ViaType = "link"
)

// FileItem returns the item of an event on a file.
func FileItem(file *vfs.FileDoc) Item {
	item := Item{
		ID:    file.DocID,
		Type:  consts.FileType,
		Name:  file.DocName,
		DirID: file.DirID,
		Mime:  file.Mime,
		Class: file.Class,
	}
	if file.Pointer != nil {
		pointer := *file.Pointer
		item.Pointer = &pointer
	}
	if file.CozyMetadata != nil {
		item.UpdatedAt = file.CozyMetadata.UpdatedAt
	}
	return item
}

// DirItem returns the item of an event on a folder.
func DirItem(dir *vfs.DirDoc) Item {
	item := Item{
		ID:    dir.DocID,
		Type:  consts.DirType,
		Name:  dir.DocName,
		DirID: dir.DirID,
	}
	if dir.CozyMetadata != nil {
		item.UpdatedAt = dir.CozyMetadata.UpdatedAt
	}
	return item
}
