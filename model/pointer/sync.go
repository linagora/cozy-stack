package pointer

import (
	"errors"
	"os"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

// applySync brings the personal pointers of the mime type to the wanted
// state: each wanted pointer is ensured, a second file of the same document
// goes, and so does every pointer not wanted. A pointer a person changed
// since the read, or that a newer command wrote, stays as it is. An empty
// list is a person without any document: all their pointers go. The mark of the sync is written when no step failed
// for a reason that may pass: a command read before it is stale.
func (r *batchRun) applySync(inst *instance.Instance, resolver *ScopeResolver, b *Batch, it *BatchItem, slug string) error {
	current, err := resolver.AllPersonalPointers(b.Mime)
	if err != nil {
		return err
	}
	untouched := func(f *vfs.FileDoc) bool { return changedSince(f, it.AsOf) || f.Pointer.AsOf.After(it.AsOf) }
	var failed, refused error
	step := func(err error) {
		switch {
		case errors.Is(err, errDefinitive):
			refused = err
		case err != nil:
			failed = err
		}
	}
	// A newer sync, run by another worker while this one lost its lock, makes
	// this one stale: it stops, and writes nothing more. The mark is read
	// before each write.
	stopped := false
	overtaken := func() bool {
		if stopped {
			return true
		}
		mark, err := rereadSyncMark(inst, b.Mime)
		if err != nil {
			step(err)
		}
		stopped = err != nil || mark.After(it.AsOf)
		return stopped
	}
	remove := func(f *vfs.FileDoc) {
		if !untouched(f) && !overtaken() {
			step(removeIfStill(inst, b.Mime, f, untouched))
		}
	}
	for _, w := range it.Wanted {
		if overtaken() {
			break
		}
		files := current[w.DocExternalID]
		delete(current, w.DocExternalID)
		kept := pick(files)
		for _, extra := range files {
			if extra != kept {
				remove(extra)
			}
		}
		// A removal that saw a newer mark stops the sync before the kept
		// pointer is completed or restored.
		if stopped {
			break
		}
		item := &BatchItem{Op: OpEnsure, Instance: it.Instance, DocExternalID: w.DocExternalID, Name: w.Name,
			Role: w.Role, OnlyIfExists: w.OnlyIfExists, Trashed: w.Trashed, AsOf: it.AsOf}
		if kept != nil {
			if err := completeFile(inst, kept); err != nil {
				step(err)
				continue
			}
			// Read again, as a completion writes a new revision, and the
			// pointer may have gone to the trash, or out of it, since the
			// inventory. A pointer a person changed since the read stays as it
			// is: no folder is made for a restore that will not happen.
			var err error
			if kept, err = inst.VFS().FileByID(kept.ID()); err != nil {
				step(err)
				continue
			}
			// Still the pointer of this document, before its identity is read: a
			// remove may have taken it meanwhile.
			if !matchesTrustedDocument(kept, b.Mime, w.DocExternalID) {
				continue
			}
			// An unchanged pointer is not written: the mark tells the older commands.
			if untouched(kept) || unchanged(kept, w) {
				continue
			}
			// Still personal, as removeIfStill checks: a folder made a drive
			// keeps the revision of its files. The drives are read again: one
			// may have been made since.
			fresh, err := NewScopeResolver(inst)
			if err != nil {
				step(err)
				continue
			}
			if place, err := fresh.placementOf(kept); err != nil || place != placePersonal {
				step(err)
				continue
			}
			if kept.Trashed && w.Trashed != nil && !*w.Trashed {
				if trashedWithItsFolder(kept) {
					continue
				}
				// Restored by the sync: never into a drive, as by a restore.
				if err := restoreOutOfDrives(inst, fresh, slug, kept); err != nil {
					step(err)
					continue
				}
			}
			if !overtaken() {
				step(updatePointer(inst, b, item, kept))
			}
			continue
		}
		if w.OnlyIfExists || (w.Trashed != nil && *w.Trashed) {
			continue
		}
		if !overtaken() {
			step(r.createIfNone(inst, resolver, b, item, slug))
		}
	}
	// The documents of a drive that ended are not in a sync read before the
	// side service learned it: their pointers stay for a while.
	var roots []string
	if len(current) > 0 && !stopped {
		if roots, err = endedRoots(inst, it.AsOf); err != nil {
			return err
		}
	}
	for _, files := range current {
		for _, f := range files {
			if kept, err := underEndedRoot(inst, f, roots); err != nil || kept {
				step(err)
				continue
			}
			remove(f)
		}
	}
	if failed != nil {
		return failed
	}
	if stopped {
		// The newer sync stands: its mark is the one.
		return refused
	}
	if err := writeSyncMark(inst, b.Mime, it.AsOf); err != nil {
		return err
	}
	return refused
}

// removeIfStill removes a pointer of the inventory after reading it again:
// it must still be the personal pointer of the document, untouched since the
// read of the service. The inventory may be older: a folder moved into a
// drive keeps the revision of the files in it.
func removeIfStill(inst *instance.Instance, mime string, read *vfs.FileDoc, untouched func(*vfs.FileDoc) bool) error {
	file, err := inst.VFS().FileByID(read.ID())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !matchesTrustedDocument(file, mime, read.Pointer.ExternalID) || untouched(file) {
		return nil
	}
	resolver, err := NewScopeResolver(inst)
	if err != nil {
		return err
	}
	if place, err := resolver.placementOf(file); err != nil || place != placePersonal {
		return err
	}
	return removePointer(inst, file)
}

// unchanged tells if an ensure of w would change nothing in the pointer.
func unchanged(f *vfs.FileDoc, w Wanted) bool {
	return f.Pointer.Role == w.Role && (w.Trashed == nil || *w.Trashed == f.Trashed) &&
		(f.Trashed || sameTitle(f.DocName, w.Name))
}

// The mark of a sync is the asOf of the last sync of the personal pointers of
// a mime type on an instance: the sync writes neither the pointers it leaves
// unchanged nor a trace of those it removes. A removed document leaves a
// tombstone with the asOf of its remove, until a sync marks it.
func syncMarkID(mime string) string {
	return "personal-" + strings.ReplaceAll(mime, "/", "_")
}

// tombstoneID keeps the mime type and the document apart: a mime type has no
// colon.
func tombstoneID(mime, docExternalID string) string {
	return "removed:" + mime + ":" + docExternalID
}

// tombstonePage is replaced by the tests.
var tombstonePage = 1000

// rereadSyncMark is how a sync reads the mark again before a write; the
// tests replace it.
var rereadSyncMark = readSyncMark

// readSyncMark returns the asOf of the last sync, or the zero time.
func readSyncMark(inst *instance.Instance, mime string) (time.Time, error) {
	return readAsOf(inst, syncMarkID(mime))
}

// removedAfter tells if the document was removed from the personal space of
// the instance after the time, since the last sync.
func removedAfter(inst *instance.Instance, mime, docExternalID string, at time.Time) (bool, error) {
	removed, err := readAsOf(inst, tombstoneID(mime, docExternalID))
	return removed.After(at), err
}

// readAsOf reads the asOf of a document of the stack, or the zero time when
// it is missing. An unreadable date counts as none.
func readAsOf(inst *instance.Instance, id string) (time.Time, error) {
	doc, err := readSyncDoc(inst, id)
	if err != nil || doc == nil {
		return time.Time{}, err
	}
	return asOfOf(doc), nil
}

// readSyncDoc reads a document of the stack, or nil when it is missing.
func readSyncDoc(inst *instance.Instance, id string) (*couchdb.JSONDoc, error) {
	var doc couchdb.JSONDoc
	err := couchdb.GetDoc(inst, consts.PointerSyncs, id, &doc)
	if couchdb.IsNotFoundError(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &doc, nil
}

// asOfOf is the asOf of a document of the stack, or the zero time when it is
// unreadable.
func asOfOf(doc *couchdb.JSONDoc) time.Time {
	raw, _ := doc.M["asOf"].(string)
	asOf, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}
	}
	return asOf
}

// writeSyncMark records the asOf of a sync, if it is later than the mark, and
// drops the tombstones it makes useless. The caller holds the pointers lock of
// the instance.
func writeSyncMark(inst *instance.Instance, mime string, asOf time.Time) error {
	newer, err := writeAsOf(inst, syncMarkID(mime), asOf)
	if err != nil || newer {
		// A newer sync stands: its own mark drops the tombstones.
		return err
	}
	// The tombstones of the mime type only, page after page.
	prefix := tombstoneID(mime, "")
	for start := prefix; ; {
		var docs []couchdb.JSONDoc
		req := &couchdb.AllDocsRequest{StartKey: start, EndKey: prefix + "￿", Limit: tombstonePage}
		if err := couchdb.GetAllDocs(inst, consts.PointerSyncs, req, &docs); err != nil {
			return err
		}
		for i := range docs {
			doc := &docs[i]
			raw, _ := doc.M["asOf"].(string)
			removed, err := time.Parse(time.RFC3339Nano, raw)
			if strings.HasPrefix(doc.ID(), prefix) && (err != nil || !removed.After(asOf)) {
				doc.Type = consts.PointerSyncs
				if err := couchdb.DeleteDoc(inst, doc); err != nil && !couchdb.IsNotFoundError(err) {
					return err
				}
			}
		}
		if len(docs) < tombstonePage {
			return nil
		}
		start = docs[len(docs)-1].ID() + "\x00"
	}
}

// writeTombstone records the asOf of the remove of a document.
func writeTombstone(inst *instance.Instance, mime, docExternalID string, asOf time.Time) error {
	_, err := writeAsOf(inst, tombstoneID(mime, docExternalID), asOf)
	return err
}

// writeAsOf records the asOf unless a later one is stored, and tells if one
// is.
func writeAsOf(inst *instance.Instance, id string, asOf time.Time) (newer bool, err error) {
	doc := couchdb.JSONDoc{Type: consts.PointerSyncs, M: map[string]interface{}{}}
	err = couchdb.GetDoc(inst, consts.PointerSyncs, id, &doc)
	if err != nil && !couchdb.IsNotFoundError(err) {
		return false, err
	}
	if raw, _ := doc.M["asOf"].(string); raw != "" {
		if previous, err := time.Parse(time.RFC3339Nano, raw); err == nil && !previous.Before(asOf) {
			return previous.After(asOf), nil
		}
	}
	doc.Type = consts.PointerSyncs
	doc.M["asOf"] = asOf.UTC().Format(time.RFC3339Nano)
	if doc.Rev() != "" {
		return false, couchdb.UpdateDoc(inst, &doc)
	}
	doc.M["_id"] = id
	return false, couchdb.CreateNamedDocWithDB(inst, &doc)
}
