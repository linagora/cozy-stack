package driveevents

import (
	"fmt"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/prefixer"
)

func fileChanged(db prefixer.Prefixer, olddoc, newdoc *vfs.FileDoc) {
	if !IsPointer(olddoc) && !IsPointer(newdoc) {
		return
	}
	switch {
	case olddoc == nil && newdoc.MovedFrom() != nil:
		// The source, destroyed, tells the move
	case olddoc == nil:
		if from := newdoc.CopiedFrom(); from != nil {
			emit(db, FileCopied, fileData(db, newdoc, from))
		} else {
			created := fileData(db, newdoc, nil)
			created.CreationProof = newdoc.CreationProof()
			emit(db, FileCreated, created)
		}
	case newdoc == nil:
		if to := olddoc.MovedTo(); to != nil {
			moved := fileData(db, olddoc, nil)
			actor := moved.Actor
			if actor == nil {
				actor = actorOfDomain(to.Instance)
			}
			arrived := &File{ID: to.ID, Instance: to.Instance, DirID: to.DirID, DriveID: to.DriveID, DriveName: driveName(to.Instance, to.DriveID), UpdatedAt: moved.UpdatedAt, Name: olddoc.DocName, Mime: olddoc.Mime, Metadata: olddoc.Metadata, Actor: actor, By: moved.By, Author: moved.Author, From: moved}
			// Published in the stream of the organisation it left: the members of
			// a drive of another organisation stay out of it
			if orgOf(db) == orgOfDomain(to.Instance) {
				withArrivalMembers(arrived, nil)
			}
			emit(db, FileMoved, arrived)
		} else {
			emit(db, FileDestroyed, fileData(db, olddoc, nil))
		}
	case !olddoc.Trashed && newdoc.Trashed:
		emit(db, FileTrashed, fileData(db, newdoc, nil))
	case olddoc.Trashed && !newdoc.Trashed:
		emit(db, FileRestored, fileData(db, newdoc, nil))
	case olddoc.DirID != newdoc.DirID:
		from := &vfs.FileRef{ID: olddoc.ID(), Instance: db.DomainName(), DirID: olddoc.DirID}
		if DriveOf != nil {
			from.DriveID = DriveOf(db, olddoc)
		}
		data := fileData(db, newdoc, from)
		withArrivalMembers(data, nil)
		emit(db, FileMoved, data)
	case olddoc.DocName != newdoc.DocName || metadataChanged(olddoc.Metadata, newdoc.Metadata):
		updated := fileData(db, newdoc, nil)
		// The name before tells the suffix the stack gave from a rename
		updated.From = &File{ID: olddoc.ID(), Instance: db.DomainName(), Name: olddoc.DocName, UpdatedAt: updated.UpdatedAt}
		emit(db, FileUpdated, updated)
	}
}

func metadataChanged(old, updated vfs.Metadata) bool {
	for _, key := range []string{ExternalIDKey, ExternalRoleKey} {
		if fmt.Sprint(old[key]) != fmt.Sprint(updated[key]) {
			return true
		}
	}
	return false
}

func fileData(db prefixer.Prefixer, doc *vfs.FileDoc, from *vfs.FileRef) *File {
	var driveID, name string
	if DriveOf != nil && !doc.Trashed {
		driveID = DriveOf(db, doc)
		name = driveName(db.DomainName(), driveID)
	}
	return fileDataIn(db, doc, from, driveID, name)
}

func fileDataIn(db prefixer.Prefixer, doc *vfs.FileDoc, from *vfs.FileRef, driveID, driveLabel string) *File {
	domain := db.DomainName()
	// The event is emitted during the write: now is its time
	now := time.Now().UTC()
	f := &File{ID: doc.ID(), Instance: domain, DirID: doc.DirID, Name: doc.DocName, Mime: doc.Mime, Metadata: doc.Metadata, Trashed: doc.Trashed, UpdatedAt: now, DriveID: driveID, DriveName: driveLabel}
	if doc.CozyMetadata != nil {
		for _, entry := range doc.CozyMetadata.UpdatedByApps {
			f.UpdatedByApps = append(f.UpdatedByApps, entry.Slug)
		}
	}
	f.WrittenBy = writtenBy(doc, now)
	f.Actor = actorOf(db)
	f.told(doc.Gesture())
	if from != nil {
		f.From = &File{ID: from.ID, Instance: from.Instance, DirID: from.DirID, DriveID: from.DriveID, UpdatedAt: now}
		if f.From.Instance == "" {
			f.From.Instance = domain
		}
	}
	return f
}

// told names who makes the write.
func (f *File) told(g vfs.Gesture) {
	f.By, f.Author = g.By, nil
	if g.Author != nil {
		f.Author = &Author{Instance: g.Author.Instance, Email: g.Author.Email}
	}
}
