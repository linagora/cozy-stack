package pointer

import (
	"fmt"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

// isFileCommand matches the ensure a side service sends to the one file of
// an event, to give it back the title of the document when the app refused a
// rename made in Drive: a name and a role, never a trash, a scope or a
// creation.
func isFileCommand(it *BatchItem) bool {
	return it.Op == OpEnsure && it.FileID != "" && it.OnlyIfExists && it.Trashed == nil && it.Scope == "" &&
		it.DirID == "" && it.MemberHost == "" && it.FallbackDestination == nil && it.Proof == "" &&
		len(it.Wanted) == 0 && validRole(it.Role) && len(it.DocExternalID) <= maxExternalID
}

// applyFile applies an ensure to the named file, personal or in a drive the
// instance owns, when it holds the identity of the document. A file that is
// gone or in the trash changes nothing; a file of another document, or a
// copy still waiting for its own, refuses the command.
func (r *batchRun) applyFile(inst *instance.Instance, b *Batch, it *BatchItem) error {
	if _, err := r.pointerApp(inst, b.Mime); err != nil {
		return err
	}
	mu := config.Lock().LongOperation(inst, "pointers")
	if err := mu.Lock(); err != nil {
		return err
	}
	defer mu.Unlock()

	file := &vfs.FileDoc{}
	err := couchdb.GetDoc(inst, consts.Files, it.FileID, file)
	if couchdb.IsNotFoundError(err) && !couchdb.IsNoDatabaseError(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if file.Type != consts.FileType || file.Trashed {
		return nil
	}
	if !matchesTrustedDocument(file, b.Mime, it.DocExternalID) {
		return fmt.Errorf("%w: the file holds no such document", errDefinitive)
	}
	resolver, err := r.resolver(inst)
	if err != nil {
		return err
	}
	scope, ok, err := resolver.FileScope(file)
	if err != nil {
		return err
	}
	if !ok && !resolver.roots.IsFileDriveRoot(file.ID()) {
		return nil
	}
	if scope == ScopePersonal {
		mark, err := readSyncMark(inst, b.Mime)
		if err != nil {
			return err
		}
		if it.AsOf.Before(mark) {
			return nil
		}
	}
	if file.Pointer.AsOf.After(it.AsOf) {
		return nil
	}
	item := *it
	if item.Role == "" {
		item.Role = file.Pointer.Role
	}
	return updatePointer(inst, b, &item, file)
}
