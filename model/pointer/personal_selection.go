package pointer

import (
	"errors"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
)

var errPersonalCreationUncoordinated = errors.New("personal pointer creation requires exclusive inventory and visibility through publication")

// selectDocument is the read phase of a preauthorized singleton ensure. The
// caller supplies the applicable sync mark, never the envelope's folder as a
// destination. Neither absence nor a reread grants permission to mutate Files.
func (target personalEnsureTarget) selectDocument(inst *instance.Instance, mark time.Time, b *Batch, item *BatchItem) (personalDocumentState, *vfs.FileDoc, error) {
	if inst == nil || b == nil || item == nil || inst.DomainName() != target.instance || len(b.Items) != 1 ||
		item.Instance != target.instance || item.DocExternalID != target.document ||
		b.App != target.app || b.Mime != target.mime || !isInitialPersonalEnsure(*item) {
		return personalDocumentAmbiguous, nil, errOutsidePersonalEnsureScope
	}
	if checkPersonalPointerCreation(item.AsOf, mark, item.OnlyIfExists) == personalCreationStale {
		return personalDocumentAmbiguous, nil, errOutsidePersonalEnsureScope
	}
	state, id, err := inspectPersonalDocument(inst, target.mime, target.document)
	// The Afero lock starts after this inventory and does not cover new
	// shares. Even a fresh absence on redelivery cannot authorize a PUT.
	if err == nil && state == personalDocumentAbsent {
		return state, nil, errPersonalCreationUncoordinated
	}
	if err != nil || state != personalDocumentExisting {
		return state, nil, err
	}
	// Never turn a vanished or incompatible match into a creation candidate.
	resolver, err := NewScopeResolver(inst)
	if err != nil {
		return personalDocumentAmbiguous, nil, err
	}
	file, scope, err := resolver.FindTrustedByFileID(target.mime, target.document, id)
	if err != nil || file == nil || file.ID() != id || file.Rev() == "" || scope != ScopePersonal {
		return personalDocumentAmbiguous, nil, err
	}
	return personalDocumentExisting, file, nil
}
