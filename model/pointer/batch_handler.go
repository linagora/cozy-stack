package pointer

import (
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
)

// errDefinitive marks an item that a redelivery cannot fix.
var errDefinitive = errors.New("definitive")

// handleBatch processes a batch body from a sender the broker identified.
// Only a batch of personal and drive commands, of creations asked from
// Drive, of commands of one file and of moves back across instances, is
// admitted, and as a whole: another app
// name or mime type than the sender's, an invalid item, another command or
// another form refuses the batch before any write. apply follows dispatchBatch's concurrency contract, marks
// the item errors a redelivery cannot fix with errDefinitive and logs them.
// A failure that may pass sends the batch again. Otherwise a refused item puts
// the batch in the dead letters, whose replay changes nothing to the items
// already applied.
func handleBatch(body []byte, sender config.PointerSender, domainOf func(string) (string, error), workers int, apply func(*Batch, *BatchItem) error) error {
	b, err := ParseBatch(body)
	if err != nil {
		return err
	}
	// The mime type as the VFS stores it, for the lookups to find the pointers.
	b.Mime, _ = vfs.ExtractMimeAndClass(b.Mime)
	if b.App != sender.App || !slices.Contains(sender.Mimes, b.Mime) {
		return malformed("the sender may not write the pointers of %s as %s", b.Mime, b.App)
	}
	for i := range b.Items {
		// The error may name the document: it stays out of the logs.
		if err := b.Items[i].check(b); err != nil {
			return malformed("item %d is invalid", i)
		}
		if !isPersonalCommand(&b.Items[i]) && !isDriveCommand(&b.Items[i]) && !isCreationFromDrive(&b.Items[i]) &&
			!isFileCommand(&b.Items[i]) && !isMoveBackAcross(&b.Items[i]) {
			return malformed("item %d is no personal, drive, creation, file or move back command", i)
		}
	}
	var refused atomic.Bool
	var mu sync.Mutex
	held := map[string]bool{}
	// A move refused across instances puts the pointer back on the instance it
	// left before the same batch removes it from the other one, and the
	// remove waits for that: a move back refused would lose the pointer.
	backs, rest := splitMovesBack(b)
	err = dispatchBatch(backs, domainOf, workers, func(b *Batch, it *BatchItem) error {
		err := apply(b, it)
		if errors.Is(err, errDefinitive) {
			refused.Store(true)
			mu.Lock()
			held[it.DocExternalID] = true
			mu.Unlock()
			return nil
		}
		return err
	})
	if err != nil {
		return err
	}
	err = dispatchBatch(rest, domainOf, workers, func(b *Batch, it *BatchItem) error {
		if it.Op == OpRemove && it.FileID != "" && held[it.DocExternalID] {
			refused.Store(true)
			return nil
		}
		err := apply(b, it)
		if errors.Is(err, errDefinitive) {
			refused.Store(true)
			return nil
		}
		return err
	})
	if err == nil && refused.Load() {
		return malformed("refused items")
	}
	return err
}

// splitMovesBack parts the moves back across instances from the other items,
// in their order.
func splitMovesBack(b *Batch) (*Batch, *Batch) {
	backs, rest := *b, *b
	backs.Items, rest.Items = nil, nil
	for _, it := range b.Items {
		if isMoveBackAcross(&it) {
			backs.Items = append(backs.Items, it)
		} else {
			rest.Items = append(rest.Items, it)
		}
	}
	return &backs, &rest
}

// isPersonalCommand matches the commands a side service sends on the
// personal pointers of a person: an ensure, a trash, a restore or a remove
// whose target no file, folder, drive, member or proof names, and the sync of
// all of them. The folder of
// the batch is not read: the app of the pointers declares its own.
func isPersonalCommand(it *BatchItem) bool {
	switch it.Op {
	case OpSync:
		// A missing or null list is no state: only [] removes every pointer.
		return it.Scope == ScopePersonal && it.Wanted != nil && !slices.ContainsFunc(it.Wanted, func(w Wanted) bool {
			return !validRole(w.Role) || len(w.DocExternalID) > maxExternalID
		})
	case OpEnsure, OpTrash, OpRestore, OpRemove:
	default:
		return false
	}
	return (it.Scope == "" || it.Scope == ScopePersonal) && it.FileID == "" && it.DirID == "" &&
		it.MemberHost == "" && it.FallbackDestination == nil && it.Proof == "" && len(it.Wanted) == 0 &&
		validRole(it.Role) && len(it.DocExternalID) <= maxExternalID
}

// maxExternalID bounds the ID of a document, which the stack stores.
const maxExternalID = 256

// validRole tells if a role is a short word, as the side services send them
// (reader, commenter, editor, administrator, owner): a role is shown, not
// interpreted.
func validRole(role string) bool {
	return utf8.RuneCountInString(role) <= 32 && !strings.ContainsFunc(role, func(r rune) bool {
		return !(r >= 'a' && r <= 'z') && r != '-' && r != '_'
	})
}
