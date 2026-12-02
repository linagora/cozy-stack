package pointer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/cozy/cozy-stack/model/driveevents"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/couchdb/mango"
	"github.com/cozy/cozy-stack/pkg/lock"
	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/cozy/cozy-stack/pkg/messaging"
	"github.com/cozy/cozy-stack/pkg/metadata"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	amqp "github.com/rabbitmq/amqp091-go"
	"golang.org/x/net/idna"
	"golang.org/x/sync/errgroup"
)

func init() {
	rabbitmq.RegisterHandler(Queue, func(p messaging.Publisher) rabbitmq.Handler {
		return NewHandler(p)
	})
	lifecycle.OnDestroyed = append(lifecycle.OnDestroyed, func(inst *instance.Instance) {
		indexedDBs.Delete(inst.DBPrefix())
	})
}

var log = logger.WithNamespace("pointer")

// ExternalIDKey is the metadata key of the document a pointer stands for.
const ExternalIDKey = "externalId"

// ExternalRoleKey is the metadata key of the role of the owner of the instance
// on the document.
const ExternalRoleKey = "externalRole"

// ExternalAsOfKey is the metadata key of the asOf of the last command applied
// to the pointer.
const ExternalAsOfKey = "externalAsOf"

// Outcome is what an item did.
type Outcome string

// The outcomes of an item.
const (
	Done  Outcome = "ok"
	Stale Outcome = "stale"
	Gone  Outcome = "gone"
)

// errDefinitive marks an item that a redelivery cannot fix.
var errDefinitive = errors.New("definitive")

// Handler applies the batches of pointer commands.
type Handler struct{}

// NewHandler returns the handler of the queue. The commands have no reply.
func NewHandler(_ messaging.Publisher) *Handler {
	return &Handler{}
}

// DefaultWorkers is how many instances of a batch are worked on at once, when
// the queue sets no workers. More workers need as many drive-events workers,
// or the events fall behind the writes: both are set in the config.
const DefaultWorkers = 1

// Handle applies every item of a batch. The items of an instance are applied
// one by one, in the order of the batch; up to workers instances at once. An
// item that can never be applied is logged and counted as handled; any other
// failure asks for the redelivery of the whole batch. An item already applied
// changes nothing again, but for an ensure older than a remove applied
// meanwhile: it makes the pointer again. A failed item does not stop the next
// ones of its instance.
func (h *Handler) Handle(_ context.Context, d amqp.Delivery) error {
	switch d.RoutingKey {
	case RoutingKeyBatch:
	case RoutingKeyDescribe:
		return describe(d.Body)
	default:
		return malformed("unknown routing key %s", d.RoutingKey)
	}
	b, err := ParseBatch(d.Body)
	if err != nil {
		return err
	}
	if !driveevents.IsPointerMime(b.Mime) {
		// Its files are made, but nothing tells of them
		log.Warnf("batch of %s with the mime %s, which is not in pointers.mimes", b.App, b.Mime)
	}
	start := time.Now()
	n := workers()
	var g errgroup.Group
	g.SetLimit(n)
	groups := byInstance(b.Items, instanceDomain, n)
	for _, items := range groups {
		g.Go(func() (err error) {
			defer func() {
				if rec := recover(); rec != nil {
					err = fmt.Errorf("panic: %v", rec)
					log.WithDomain(items[0].Instance).Errorf("%s\n%s", err, debug.Stack())
				}
			}()
			for _, it := range items {
				if failed := applyAndLog(b, it); failed != nil {
					err = failed
				}
			}
			return err
		})
	}
	err = g.Wait()
	log.Debugf("batch of %d items on %d instances applied in %s", len(b.Items), len(groups), time.Since(start))
	if err != nil {
		return fmt.Errorf("%s: %w", RoutingKeyBatch, err)
	}
	return nil
}

// applyAndLog applies an item and returns its error only if a redelivery may
// fix it.
func applyAndLog(b *Batch, it *Item) error {
	outcome, err := Apply(b, it)
	switch {
	case err == nil:
		log.WithDomain(it.Instance).Debugf("%s %s: %s", it.Op, it.ExternalID, outcome)
	case errors.Is(err, errDefinitive):
		log.WithDomain(it.Instance).Warnf("%s %s dropped: %s", it.Op, it.ExternalID, err)
	default:
		log.WithDomain(it.Instance).Errorf("%s %s failed: %s", it.Op, it.ExternalID, err)
		return err
	}
	return nil
}

// byInstance splits the items by instance, in the order of the batch, with
// domainOf naming the instance of an item, called up to workers at once. Two
// items on an instance may touch one file under two externalIds, or the same
// pointer with the same asOf, or race on a name in a folder: only their order
// tells which one wins. A batch never reaches an instance by two paths (an
// item redirected to the owner of a drive is applied in the group of the
// instance it names, alongside the group of the owner), which would undo that
// order.
func byInstance(items []Item, domainOf func(string) string, workers int) [][]*Item {
	keys := map[string]string{}
	seen := map[string]bool{}
	var mu sync.Mutex
	var resolve errgroup.Group
	resolve.SetLimit(workers)
	for i := range items {
		domain := items[i].Instance
		if seen[domain] {
			continue
		}
		seen[domain] = true
		resolve.Go(func() error {
			key := domainOf(domain)
			mu.Lock()
			keys[domain] = key
			mu.Unlock()
			return nil
		})
	}
	_ = resolve.Wait()

	var groups [][]*Item
	index := map[string]int{}
	for i := range items {
		key := keys[items[i].Instance]
		n, ok := index[key]
		if !ok {
			n = len(groups)
			index[key] = n
			groups = append(groups, nil)
		}
		groups[n] = append(groups[n], &items[i])
	}
	return groups
}

// instanceDomain is the domain of the instance GetInstance finds for an item,
// aliases included, or the normalized domain when there is none.
func instanceDomain(domain string) string {
	if inst, err := lifecycle.GetInstance(domain); err == nil {
		return inst.Domain
	}
	return normalizedDomain(domain)
}

// normalizedDomain is the domain the way validateDomain reads it.
func normalizedDomain(domain string) string {
	if u, err := idna.ToUnicode(domain); err == nil {
		domain = u
	}
	return strings.ToLower(strings.TrimSpace(domain))
}

// pointerLock is the lock of the pointer commands of an instance; replaced by
// the tests.
var pointerLock = func(inst *instance.Instance) lock.ErrorRWLocker {
	return config.Lock().ReadWrite(inst, "pointers")
}

// workers is the setting of the queue, or DefaultWorkers.
func workers() int {
	for _, ex := range config.GetConfig().RabbitMQ.Exchanges {
		for _, q := range ex.Queues {
			if q.Name == Queue && q.Workers > 0 {
				return q.Workers
			}
		}
	}
	return DefaultWorkers
}

// permanentVFSErrors are the answers of the VFS that a redelivery cannot change.
var permanentVFSErrors = []error{
	vfs.ErrParentDoesNotExist, vfs.ErrParentInTrash, vfs.ErrForbiddenDocMove,
	vfs.ErrIllegalFilename, vfs.ErrIllegalPath, vfs.ErrIllegalMime, vfs.ErrFileInTrash, os.ErrExist,
}

// Apply applies one item, under a lock on its document on its instance. An
// error it returns is definitive when a redelivery cannot fix it.
func Apply(b *Batch, it *Item) (Outcome, error) {
	outcome, err := apply(b, it)
	return outcome, permanentOrNot(err)
}

// permanentOrNot marks as definitive an error of the VFS a redelivery cannot change.
func permanentOrNot(err error) error {
	for _, permanent := range permanentVFSErrors {
		if errors.Is(err, permanent) && !errors.Is(err, errDefinitive) {
			return fmt.Errorf("%w: %w", errDefinitive, err)
		}
	}
	return err
}

func apply(b *Batch, it *Item) (Outcome, error) {
	if err := it.check(b); err != nil {
		return "", fmt.Errorf("%w: %s", errDefinitive, err)
	}
	inst, err := lifecycle.GetInstance(it.Instance)
	if err != nil {
		if errors.Is(err, instance.ErrNotFound) {
			return "", fmt.Errorf("%w: unknown instance %s", errDefinitive, it.Instance)
		}
		return "", err
	}
	if it.Op == OpSync {
		return applySync(inst, b, it)
	}
	if it.Op == OpEnsure && it.DirID != "" {
		// The folder may be gone (deleted meanwhile, or lost): the pointer goes
		// to its fallback, or stays out of it
		if _, err := inst.VFS().DirByID(it.DirID); err != nil {
			if !os.IsNotExist(err) && !couchdb.IsNotFoundError(err) {
				return "", err
			}
			// A folder of a shared drive, as the Drive of a member shows it: the
			// pointer goes to the drive, on its owner, if the member writes to it
			if owner := sharing.OwnerOfDriveDir(inst, it.DirID); owner != "" && it.Member == "" {
				redirected := *it
				// The fileId names a file of this instance, none of the owner
				redirected.Instance, redirected.Member, redirected.Role, redirected.FileID = owner, inst.Domain, "", ""
				if redirected.Fallback == nil && b.Folder != "" {
					redirected.Fallback = &Fallback{Instance: inst.Domain, Folder: b.Folder}
				}
				return apply(b, &redirected)
			}
			log.WithDomain(inst.Domain).Warnf("ensure %s: folder %s is gone", it.ExternalID, it.DirID)
			if it.Fallback != nil {
				return applyFallback(b, it)
			}
			if b.Folder == "" {
				return "", fmt.Errorf("%w: the folder %s is gone, and the batch names none", errDefinitive, it.DirID)
			}
			it.DirID, it.Member, it.Scope, it.Proof = "", "", "", ""
		}
	}
	if it.Op == OpEnsure && it.Member != "" && it.DirID != "" {
		if sharing.WritableDriveOfDir(inst, it.DirID, it.Member) == "" {
			if it.Fallback == nil {
				return "", fmt.Errorf("%w: %s writes in no drive of %s holding %s", errDefinitive, it.Member, it.Instance, it.DirID)
			}
			return applyFallback(b, it)
		}
	}
	// One lock per instance: the locks are never freed in memory, and one per
	// document would grow with the pointers the night touches
	mu := pointerLock(inst)
	if err := mu.Lock(); err != nil {
		return "", err
	}
	defer mu.Unlock()

	at, err := it.lookupPlace(inst)
	if err != nil {
		return "", err
	}
	file, err := find(inst, b.Mime, it.FileID, it.ExternalID, at)
	if err != nil {
		return "", err
	}
	if stale, err := staleByMark(inst, b, it, file, at); err != nil || stale {
		return Stale, err
	}
	if file != nil && olderThanApplied(file, it.AsOf) {
		return Stale, nil
	}
	switch it.Op {
	case OpEnsure:
		if file == nil && it.OnlyIfExists {
			return Gone, nil
		}
		// A trash or a restore made since the read wins: its own event follows
		if file != nil && it.Trashed != nil && *it.Trashed != file.Trashed && !changedSince(file, it.AsOf) {
			if file, err = trashOrRestore(inst, b, it, file, *it.Trashed); err != nil {
				return "", err
			}
		}
		_, err = Ensure(inst, b, it, file)
		return Done, err
	case OpRemove:
		if file == nil {
			return Gone, nil
		}
		if it.guarded && changedSince(file, it.AsOf) {
			return Stale, nil
		}
		markWrite(inst, file, b.App, it.AsOf)
		return Done, inst.VFS().DestroyFile(file)
	case OpTrash, OpRestore:
		if file == nil {
			return Gone, nil
		}
		if (it.Op == OpTrash) == file.Trashed {
			return Done, nil
		}
		_, err = trashOrRestore(inst, b, it, file, it.Op == OpTrash)
		return Done, err
	}
	return "", fmt.Errorf("%w: unknown op %q", errDefinitive, it.Op)
}

func trashOrRestore(inst *instance.Instance, b *Batch, it *Item, file *vfs.FileDoc, trash bool) (*vfs.FileDoc, error) {
	markWrite(inst, file, b.App, it.AsOf)
	if trash {
		return vfs.TrashFile(inst.VFS(), file)
	}
	return vfs.RestoreFile(inst.VFS(), file)
}

// applyFallback applies an ensure to its fallback instance and folder.
func applyFallback(b *Batch, it *Item) (Outcome, error) {
	fb := *it
	// The fileId names a file of the first instance: on the fallback one the
	// pointer is found by its externalId, else each redelivery would write one more
	fb.Instance, fb.DirID, fb.Member, fb.Scope, fb.Fallback, fb.FileID, fb.Proof = it.Fallback.Instance, "", "", "", nil, "", ""
	fbBatch := *b
	fbBatch.Folder = it.Fallback.Folder
	return apply(&fbBatch, &fb)
}

// olderThanApplied tells if asOf is older than the last command applied to
// the pointer. The writes of a person leave externalAsOf as it is.
func olderThanApplied(file *vfs.FileDoc, asOf time.Time) bool {
	applied := appliedAsOf(file)
	return !applied.IsZero() && asOf.Before(applied)
}

// appliedAsOf returns the asOf of the last command applied to the pointer, or
// the zero time.
func appliedAsOf(file *vfs.FileDoc) time.Time {
	raw, _ := file.Metadata[ExternalAsOfKey].(string)
	applied, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}
	}
	return applied
}

// Ensure creates the pointer of a document, or brings the existing one to the
// wanted name, folder and metadata. A pointer in the trash is left there.
func Ensure(inst *instance.Instance, b *Batch, it *Item, file *vfs.FileDoc) (*vfs.FileDoc, error) {
	fs := inst.VFS()
	meta := vfs.Metadata{ExternalIDKey: it.ExternalID, ExternalAsOfKey: it.AsOf.UTC().Format(time.RFC3339Nano)}
	if it.Role != "" {
		meta[ExternalRoleKey] = it.Role
	}
	if file != nil {
		return update(inst, file, b, it, meta)
	}
	dirID := it.DirID
	if dirID == "" {
		dir, err := vfs.MkdirAll(fs, "/"+b.Folder)
		if err != nil {
			return nil, err
		}
		dirID = dir.ID()
	}
	now := time.Now()
	doc, err := vfs.NewFileDoc(it.Name, dirID, 0, nil, b.Mime, "", now, false, false, false, nil)
	if err != nil {
		return nil, err
	}
	doc.Metadata = meta
	doc.CozyMetadata = vfs.NewCozyMetadata(inst.PageURL("/", nil))
	doc.CozyMetadata.CreatedByApp = b.App
	doc.CozyMetadata.UpdatedByApp(&metadata.UpdatedByAppEntry{Slug: b.App, Date: now, Instance: inst.PageURL("/", nil)})
	if it.DirID != "" {
		doc.MarkCreationProof(it.Proof)
	}
	doc.DocName = uniqueName(fs, dirID, doc.DocName)
	f, err := fs.CreateFile(doc, nil)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	return doc, nil
}

// lookupPlace tells where the item looks for its pointer: in the trees of the
// shared drives the instance owns, in the folders of its other sharings, or
// among its personal pointers. An explicit scope wins, then a member, then the
// place of the dirId of an ensure.
func (it *Item) lookupPlace(inst *instance.Instance) (place, error) {
	switch {
	case it.Scope == ScopeDrive || (it.Scope == "" && it.Member != ""):
		return placeDrive, nil
	case it.Scope != "" || it.Op != OpEnsure || it.DirID == "" || it.FileID != "":
		return placePersonal, nil
	}
	dir, err := inst.VFS().DirByID(it.DirID)
	if err != nil {
		if os.IsNotExist(err) || couchdb.IsNotFoundError(err) {
			return placePersonal, nil
		}
		return placePersonal, err
	}
	where, err := newPlacer(inst)
	if err != nil {
		return placePersonal, err
	}
	return where.ofPath(dir.Fullpath), nil
}

// find returns the file an item names: by fileId when it has one, which must
// be a pointer of the document and of the mime of the batch, else a copy made
// in Drive that the service takes in. Any other file is left alone, as if it
// was not found.
func find(inst *instance.Instance, mime string, fileID, externalID string, at place) (*vfs.FileDoc, error) {
	if fileID != "" {
		file, err := inst.VFS().FileByID(fileID)
		if err == nil {
			id, _ := file.Metadata[ExternalIDKey].(string)
			if !isUnhandledCopy(file) && (id != externalID || file.Mime != mime) {
				log.WithDomain(inst.Domain).Warnf("file %s is no pointer of %s", fileID, externalID)
				return nil, nil
			}
			return file, nil
		}
		if !os.IsNotExist(err) && !couchdb.IsNotFoundError(err) {
			return nil, err
		}
		// The file the command names is gone: never another pointer of the
		// document, which a redelivered remove would destroy
		return nil, nil
	}
	return findInScope(inst, mime, externalID, at)
}

// findInScope returns the pointer of a document at a place: an instance holds
// the pointer of a document in a drive it owns, in the folder of a sharing, and
// the personal one.
func findInScope(inst *instance.Instance, mime, externalID string, at place) (*vfs.FileDoc, error) {
	all, err := findAll(inst, externalID)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	var candidates []*vfs.FileDoc
	for _, f := range all {
		if f.Mime == mime {
			candidates = append(candidates, f)
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	where, err := newPlacer(inst)
	if err != nil {
		return nil, err
	}
	for _, f := range candidates {
		in, err := where.isIn(f, at)
		if err != nil {
			return nil, err
		}
		if in {
			return f, nil
		}
	}
	return nil, nil
}

var externalIDIndex = mango.MakeIndex(consts.Files, "by-external-id", mango.IndexDef{Fields: []string{"metadata.externalId"}})

// FindByExternalID returns the pointer of a document on the instance, or nil.
// A pointer in the trash counts: it is the same file. A copy made in Drive
// that the service has not taken in yet is not: it keeps the externalId of
// its source.
func FindByExternalID(inst *instance.Instance, externalID string) (*vfs.FileDoc, error) {
	files, err := findAll(inst, externalID)
	if err != nil || len(files) == 0 {
		return nil, err
	}
	return files[0], nil
}

// findAll returns the files of the instance holding the document, but the
// copies not taken in yet.
func findAll(inst *instance.Instance, externalID string) ([]*vfs.FileDoc, error) {
	if externalID == "" {
		return nil, nil
	}
	// shortcut: a source with more than 100 unhandled copies on one instance may be missed; a mango filter on the mark would lift it
	files, err := findPointers(inst, mango.And(mango.Equal("type", consts.FileType), mango.Equal("metadata.externalId", externalID)), 100)
	if err != nil {
		return nil, err
	}
	handled := files[:0]
	for _, f := range files {
		if !isUnhandledCopy(f) {
			handled = append(handled, f)
		}
	}
	return handled, nil
}

// isUnhandledCopy tells if the file is a copy of a pointer made in Drive that
// the service has not taken in yet.
func isUnhandledCopy(f *vfs.FileDoc) bool {
	_, ok := f.Metadata[vfs.MetadataExternalCopyOf]
	return ok
}

// List returns every pointer of the instance.
func List(inst *instance.Instance) ([]*vfs.FileDoc, error) {
	return findPointers(inst, mango.And(mango.Equal("type", consts.FileType), mango.Exists("metadata.externalId")), 10000)
}

// indexedDBs are the instances whose index by externalId this process has
// declared: declaring it on every lookup saturates CouchDB under load.
var indexedDBs sync.Map

// defineIndex is replaced by the tests.
var defineIndex = couchdb.DefineIndex

func ensureIndex(inst *instance.Instance) error {
	if _, ok := indexedDBs.Load(inst.DBPrefix()); ok {
		return nil
	}
	if err := defineIndex(inst, externalIDIndex); err != nil {
		return err
	}
	indexedDBs.Store(inst.DBPrefix(), struct{}{})
	return nil
}

func findPointers(inst *instance.Instance, selector mango.Filter, limit int) ([]*vfs.FileDoc, error) {
	if err := ensureIndex(inst); err != nil {
		return nil, err
	}
	var files []*vfs.FileDoc
	req := &couchdb.FindRequest{UseIndex: "by-external-id", Selector: selector, Limit: limit}
	err := couchdb.FindDocs(inst, consts.Files, req, &files)
	if couchdb.IsNoIndexError(err) || couchdb.IsNoDatabaseError(err) {
		// Another process destroyed and recreated the instance: its index, or
		// its database of files, is gone. Declaring the index creates both.
		indexedDBs.Delete(inst.DBPrefix())
		if err = ensureIndex(inst); err != nil {
			return nil, err
		}
		files = nil
		err = couchdb.FindDocs(inst, consts.Files, req, &files)
	}
	if err != nil {
		return nil, err
	}
	return files, nil
}

func update(inst *instance.Instance, file *vfs.FileDoc, b *Batch, it *Item, meta vfs.Metadata) (*vfs.FileDoc, error) {
	fs := inst.VFS()
	patch := &vfs.DocPatch{}
	merged := vfs.Metadata{}
	for k, v := range file.Metadata {
		merged[k] = v
	}
	for k, v := range meta {
		merged[k] = v
	}
	if it.Role == "" {
		delete(merged, ExternalRoleKey)
	}
	// The service took the copy in: it points to its own document now
	delete(merged, vfs.MetadataExternalCopyOf)
	// The asOf is written even when nothing else changes: an older command
	// arriving later must find it
	patch.Metadata = &merged
	// A new extension would give the file another mime, and take it out of the
	// pointers of the batch
	patch.Mime = &b.Mime
	moves := !file.Trashed && it.DirID != "" && file.DirID != it.DirID
	if moves {
		dirID := it.DirID
		patch.DirID = &dirID
	}
	if !file.Trashed && (file.DocName != it.Name || moves) {
		// The name is taken in the folder the file ends in
		target := file.DirID
		if moves {
			target = it.DirID
		}
		name := uniqueName(fs, target, it.Name)
		if name != file.DocName {
			patch.Name = &name
		}
	}
	now := time.Now()
	patch.UpdatedAt = &now
	markWrite(inst, file, b.App, it.AsOf)
	return vfs.ModifyFileMetadata(fs, file, patch)
}

// maxSuffix is the last number uniqueName writes: the suffixes of the stack are
// " (2)" to " (99)", and only those (see takenSuffix).
const maxSuffix = 99

// uniqueName suffixes the name when a file or a folder of the folder has it, as
// Drive does: "A (2).docs-note".
func uniqueName(fs vfs.VFS, dirID, name string) string {
	ext := path.Ext(name)
	base := name[:len(name)-len(ext)]
	candidate := name
	for i := 2; i <= maxSuffix; i++ {
		exists, err := fs.GetIndexer().DirChildExists(dirID, candidate)
		if err != nil || !exists {
			return candidate
		}
		candidate = fmt.Sprintf("%s (%d)%s", base, i, ext)
	}
	return candidate
}

// markWrite names the service in the file, so the consumers of the file events
// tell its writes from the ones of a person.
func markWrite(inst *instance.Instance, file *vfs.FileDoc, app string, asOf time.Time) {
	if file.CozyMetadata == nil {
		file.CozyMetadata = vfs.NewCozyMetadata(inst.PageURL("/", nil))
	}
	file.CozyMetadata.UpdatedByApp(&metadata.UpdatedByAppEntry{Slug: app, Date: time.Now(), Instance: inst.PageURL("/", nil)})
	if file.Metadata == nil {
		file.Metadata = vfs.Metadata{}
	}
	file.Metadata[ExternalAsOfKey] = asOf.UTC().Format(time.RFC3339Nano)
}
