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
	// Trashed is for a file or a folder moved to the trash.
	Trashed Action = "trashed"
	// Restored is for a file or a folder taken out of the trash.
	Restored Action = "restored"
	// Opened is for a file whose content is read to be shown, or a folder that
	// is listed.
	Opened Action = "opened"
	// Downloaded is for a file or a folder that is downloaded.
	Downloaded Action = "downloaded"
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
}

// Event is one action of one actor on one item.
type Event struct {
	Action Action
	Item   Item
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

// ItemOf returns the item of an event on a folder or a file, the other one
// being nil.
func ItemOf(dir *vfs.DirDoc, file *vfs.FileDoc) Item {
	if file != nil {
		return FileItem(file)
	}
	return DirItem(dir)
}
