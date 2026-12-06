package pointer

import (
	"errors"
	"sort"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
)

// applySync brings the pointers of the scope to the wanted state: each wanted
// pointer is ensured, every other one goes, and so does a second file for the
// same document. Each step is an item of its own, under the asOf of the sync.
func applySync(inst *instance.Instance, b *Batch, it *Item) (Outcome, error) {
	mark, err := readSyncMark(inst, b.Mime)
	if err != nil {
		return "", err
	}
	if it.AsOf.Before(mark) {
		return Stale, nil
	}
	files, err := List(inst)
	if err != nil {
		return "", err
	}
	where, err := newPlacer(inst)
	if err != nil {
		return "", err
	}
	current := map[string][]*vfs.FileDoc{}
	for _, f := range files {
		// A copy not taken in yet is the side service's to handle: it is no
		// second pointer of its source
		if f.Mime != b.Mime || isUnhandledCopy(f) {
			continue
		}
		out, err := where.outOfScope(f)
		if err != nil {
			// A file whose place is unknown could be in a drive: nothing is removed
			return "", err
		}
		if out {
			continue
		}
		id, _ := f.Metadata[ExternalIDKey].(string)
		current[id] = append(current[id], f)
	}

	var steps []Item
	remove := func(id string, f *vfs.FileDoc) {
		steps = append(steps, Item{Op: OpRemove, Instance: it.Instance, ExternalID: id, FileID: f.ID(), AsOf: it.AsOf, guarded: true})
	}
	for _, w := range it.Wanted {
		existing := current[w.ExternalID]
		delete(current, w.ExternalID)
		var kept *vfs.FileDoc
		if len(existing) > 0 {
			// The first one made stays: the others are leftovers
			sort.SliceStable(existing, func(i, j int) bool { return existing[i].CreatedAt.Before(existing[j].CreatedAt) })
			kept = existing[0]
			for _, extra := range existing[1:] {
				remove(w.ExternalID, extra)
			}
		}
		if kept == nil && w.OnlyIfExists {
			continue
		}
		// An unchanged pointer is not written: the mark of the sync tells the
		// commands read before it that they are stale
		if kept != nil && unchanged(kept, w) {
			continue
		}
		step := Item{Op: OpEnsure, Instance: it.Instance, ExternalID: w.ExternalID, Name: w.Name, Role: w.Role, OnlyIfExists: w.OnlyIfExists, Trashed: w.Trashed, AsOf: it.AsOf, guarded: true}
		if kept != nil {
			step.FileID = kept.ID()
		}
		steps = append(steps, step)
	}
	for id, extra := range current {
		for _, f := range extra {
			remove(id, f)
		}
	}

	var transient error
	for i := range steps {
		step := &steps[i]
		if _, err := Apply(b, step); err != nil {
			if errors.Is(err, errDefinitive) {
				log.WithDomain(it.Instance).Warnf("sync %s %s dropped: %s", step.Op, step.ExternalID, err)
			} else {
				transient = err
			}
		}
	}
	if transient != nil {
		return Done, transient
	}
	return Done, writeSyncMark(inst, b.Mime, it.AsOf)
}
