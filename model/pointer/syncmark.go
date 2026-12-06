package pointer

import (
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

// The mark of a sync is the asOf of the last sync of the personal pointers of
// a mime on an instance, kept in one small document. A command read before it
// is stale for a personal pointer, whether or not the sync wrote the pointer:
// the sync does not write the pointers it leaves unchanged, and a pointer it
// removed leaves no trace.
const syncMarkAsOfKey = "asOf"

func syncMarkID(mime string) string {
	return "personal-" + strings.NewReplacer("/", "_").Replace(mime)
}

// readSyncMark returns the asOf of the last sync, or the zero time.
func readSyncMark(inst *instance.Instance, mime string) (time.Time, error) {
	var doc couchdb.JSONDoc
	if err := couchdb.GetDoc(inst, consts.PointerSyncs, syncMarkID(mime), &doc); err != nil {
		if couchdb.IsNotFoundError(err) {
			return time.Time{}, nil
		}
		return time.Time{}, err
	}
	raw, _ := doc.M[syncMarkAsOfKey].(string)
	asOf, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, nil
	}
	return asOf, nil
}

// writeSyncMark records the asOf of a sync, if it is later than the mark.
func writeSyncMark(inst *instance.Instance, mime string, asOf time.Time) error {
	mu := config.Lock().ReadWrite(inst, "pointers")
	if err := mu.Lock(); err != nil {
		return err
	}
	defer mu.Unlock()

	var doc couchdb.JSONDoc
	err := couchdb.GetDoc(inst, consts.PointerSyncs, syncMarkID(mime), &doc)
	if err != nil && !couchdb.IsNotFoundError(err) {
		return err
	}
	value := asOf.UTC().Format(time.RFC3339Nano)
	if err == nil {
		if raw, _ := doc.M[syncMarkAsOfKey].(string); raw != "" {
			if previous, perr := time.Parse(time.RFC3339Nano, raw); perr == nil && !previous.Before(asOf) {
				return nil
			}
		}
		doc.Type = consts.PointerSyncs
		doc.M[syncMarkAsOfKey] = value
		return couchdb.UpdateDoc(inst, &doc)
	}
	doc = couchdb.JSONDoc{Type: consts.PointerSyncs, M: map[string]interface{}{"_id": syncMarkID(mime), syncMarkAsOfKey: value}}
	return couchdb.CreateNamedDocWithDB(inst, &doc)
}
