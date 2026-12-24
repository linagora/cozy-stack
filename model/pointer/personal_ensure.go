package pointer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/cozy/cozy-stack/model/app"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/messaging"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/gofrs/uuid/v5"
	amqp "github.com/rabbitmq/amqp091-go"
)

func init() {
	rabbitmq.RegisterHandler(Queue, func(messaging.Publisher) rabbitmq.Handler {
		conf := config.GetConfig()
		if !conf.PointerCommands {
			return nil
		}
		h := commandHandler{senders: map[string]config.PointerSender{}}
		for _, sender := range conf.PointerSenders {
			mimes := make([]string, len(sender.Mimes))
			for i, mime := range sender.Mimes {
				mimes[i], _ = vfs.ExtractMimeAndClass(mime)
			}
			sender.Mimes = mimes
			h.senders[sender.User] = sender
		}
		return h
	})
}

// commandHandler consumes the pointer commands of the side services.
type commandHandler struct {
	// senders are the side services, by RabbitMQ user.
	senders map[string]config.PointerSender
}

func (h commandHandler) Handle(ctx context.Context, d amqp.Delivery) error {
	if d.RoutingKey != RoutingKeyBatch {
		return malformed("routing key %s is not handled", d.RoutingKey)
	}
	// The broker refuses a user-id that is not the user of the connection.
	sender, ok := h.senders[d.UserId]
	if !ok || d.UserId == "" {
		return malformed("%q is no pointer sender", d.UserId)
	}
	run := &batchRun{apps: map[string]string{}}
	err := handleBatch(d.Body, sender, instanceKey, 1, run.applyPersonalEnsure)
	if err != nil && !errors.Is(err, rabbitmq.ErrMalformed) {
		backOff(ctx, d)
	}
	return err
}

// backOff waits before a failed batch goes back to the queue, longer at each
// delivery, so that a short outage of CouchDB does not use up the delivery
// limit at once: 1, 2, 4, 8 then 16 s. The queue has one active consumer:
// the wait holds the commands of every instance.
func backOff(ctx context.Context, d amqp.Delivery) {
	select {
	case <-ctx.Done():
	case <-time.After(backOffDelay(d)):
	}
}

// backOffDelay reads the count of the previous deliveries that a quorum queue
// sets, whatever integer type the broker gives it.
func backOffDelay(d amqp.Delivery) time.Duration {
	var count int64
	switch n := d.Headers["x-delivery-count"].(type) {
	case int64:
		count = n
	case int32:
		count = int64(n)
	case int:
		count = int64(n)
	}
	return time.Second << min(max(count, 0), 4)
}

// instanceKey is the domain of the instance an item names, aliases included.
func instanceKey(domain string) string {
	if inst, err := lifecycle.GetInstance(domain); err == nil {
		return inst.Domain
	}
	return domain
}

// batchRun keeps what the items of a batch read on their instance.
type batchRun struct {
	mu sync.Mutex
	// apps is the app of the pointers, by instance.
	apps map[string]string
}

func (r *batchRun) applyPersonalEnsure(b *Batch, it *BatchItem) error {
	inst, err := lifecycle.GetInstance(it.Instance)
	if errors.Is(err, instance.ErrNotFound) || errors.Is(err, instance.ErrIllegalDomain) {
		log.WithDomain(it.Instance).Warn("ensure refused: unknown instance")
		return fmt.Errorf("%w: unknown instance", errDefinitive)
	}
	if err != nil {
		return err
	}
	if inst.Blocked || inst.Deleting {
		log.WithDomain(inst.Domain).Warn("ensure refused: blocked or deleted instance")
		return fmt.Errorf("%w: blocked or deleted instance", errDefinitive)
	}
	err = r.ensurePersonalPointer(inst, b, it)
	if errors.Is(err, errDefinitive) {
		log.WithDomain(inst.Domain).Warnf("ensure refused: %s", err)
	} else if err != nil {
		log.WithDomain(inst.Domain).Errorf("ensure failed: %s", err)
	}
	return err
}

// ensurePersonalPointer creates the personal pointer of a document, in the
// folder of the app whose manifest declares the pointers of the batch, unless
// the instance already holds one. An existing pointer is left as it is, but
// for the storage an interrupted creation left out.
func (r *batchRun) ensurePersonalPointer(inst *instance.Instance, b *Batch, it *BatchItem) error {
	slug, err := r.pointerApp(inst, b.Mime)
	if err != nil {
		return err
	}
	// One lock per instance: the commands of the instance never interleave.
	// Renewed while held, as a command can outlast a lease.
	mu := config.Lock().LongOperation(inst, "pointers")
	if err := mu.Lock(); err != nil {
		return err
	}
	defer mu.Unlock()

	resolver, err := NewScopeResolver(inst)
	if err != nil {
		return err
	}
	if exists, err := resolver.HasPersonalPointer(b.Mime, it.DocExternalID); err != nil || exists {
		if err == nil {
			err = completeStorage(inst, resolver, b.Mime, it.DocExternalID)
		}
		return err
	}
	// The manifest may have changed since the app was found for the batch.
	if err := checkPointerApp(inst, slug, b.Mime); err != nil {
		return err
	}
	dir, err := EnsureFolder(inst, slug)
	if errors.Is(err, errUnsafeFolder) || errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%w: no folder for the pointers of %s: %w", errDefinitive, slug, err)
	}
	if err != nil {
		return err
	}
	return createPointer(inst, resolver, b, it, dir)
}

// completeStorage gives back its empty content to a personal pointer whose
// creation stopped between the Files document and the storage (Afero writes
// the document first, then moves the content in place).
func completeStorage(inst *instance.Instance, r *ScopeResolver, mime, docExternalID string) error {
	for after := ""; ; {
		files, err := r.documentPage(mime, docExternalID, after, trustedDocumentLookup)
		if err != nil {
			return err
		}
		for _, file := range files {
			if file.Type != consts.FileType || !matchesTrustedDocument(file, mime, docExternalID) {
				continue
			}
			// A pointer in no known place has no storage path to complete.
			if place, err := r.placementOf(file); err != nil {
				return err
			} else if place != placePersonal {
				continue
			}
			if err := completeFile(inst, file); err != nil {
				return err
			}
		}
		if len(files) < lookupPageSize {
			return nil
		}
		after = files[len(files)-1].ID()
	}
}

// openFile is replaced by the tests.
var openFile = openStorage

func openStorage(fs vfs.VFS, file *vfs.FileDoc) (vfs.File, error) { return fs.OpenFile(file) }

// completeFile gives back its empty content to a live empty pointer whose
// storage is confirmed missing. Another read error is returned, for a retry:
// the content may only be out of reach.
func completeFile(inst *instance.Instance, file *vfs.FileDoc) error {
	if file.ByteSize != 0 || file.Trashed {
		return nil
	}
	fs := inst.VFS()
	f, err := openFile(fs, file)
	if err == nil {
		return f.Close()
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// Rewriting an empty content loses nothing.
	completed := file.Clone().(*vfs.FileDoc)
	completed.MD5Sum = nil
	f, err = fs.CreateFile(completed, file)
	if err != nil {
		return err
	}
	return f.Close()
}

// completeByID completes the pointer another writer committed under this ID.
func completeByID(inst *instance.Instance, id string) error {
	file, err := inst.VFS().FileByID(id)
	if err != nil {
		return err
	}
	return completeFile(inst, file)
}

// pointerApp is the slug of the one installed webapp whose manifest declares
// the pointers of the mime type of the batch.
func (r *batchRun) pointerApp(inst *instance.Instance, mime string) (string, error) {
	r.mu.Lock()
	slug, ok := r.apps[inst.Domain]
	r.mu.Unlock()
	if ok {
		return slug, nil
	}
	slug, err := pointerApp(inst, mime)
	if err == nil {
		r.mu.Lock()
		r.apps[inst.Domain] = slug
		r.mu.Unlock()
	}
	return slug, err
}

func pointerApp(inst *instance.Instance, mime string) (string, error) {
	apps, err := app.ListWebappsForIntents(inst)
	if err != nil {
		return "", err
	}
	var slugs []string
	for _, a := range apps {
		if !a.DeclaresPointers(mime) {
			continue
		}
		// The listing has no state: an app being installed or updated holds no pointer.
		if err := checkPointerApp(inst, a.Slug(), mime); errors.Is(err, errNotPointerApp) {
			continue
		} else if err != nil {
			return "", err
		}
		slugs = append(slugs, a.Slug())
	}
	if len(slugs) != 1 {
		return "", fmt.Errorf("%w: %d ready webapps declare the pointers of %s", errDefinitive, len(slugs), mime)
	}
	return slugs[0], nil
}

var errNotPointerApp = errors.New("the app is not ready or does not declare these pointers")

// checkPointerApp tells if the webapp is ready and declares the pointers of
// the mime type, from its full manifest.
func checkPointerApp(inst *instance.Instance, slug, mime string) error {
	manifest, err := app.GetWebappBySlug(inst, slug)
	if errors.Is(err, app.ErrNotFound) {
		return errNotPointerApp
	}
	if err != nil {
		return err
	}
	if manifest.State() != app.Ready || !manifest.DeclaresPointers(mime) {
		return errNotPointerApp
	}
	return nil
}

// createPointer writes an empty pointer file through the VFS of the instance,
// with its server-owned identity, under an ID drawn from the document: two
// writers of the same pointer, one of them after losing its lock, commit one
// file. A name taken in the folder gets a suffix, "A (2).docs-note". The
// folder is checked again right before the write; a share or a move made
// after that check can still show the title there.
func createPointer(inst *instance.Instance, r *ScopeResolver, b *Batch, it *BatchItem, dir *vfs.DirDoc) error {
	fs := inst.VFS()
	mime, class := vfs.ExtractMimeAndClass(b.Mime)
	id, err := r.personalPointerID(mime, it.DocExternalID)
	if err != nil {
		return err
	}
	if id == "" {
		// Another writer committed it: its storage may still be missing.
		return completeStorage(inst, r, mime, it.DocExternalID)
	}
	if current, err := privateFolder(inst, dir.ID()); err != nil {
		return err
	} else if current == nil {
		return errUnsafeFolder
	}
	name := it.Name
	for retried := false; ; retried = true {
		doc, err := vfs.NewFileDoc(name, dir.ID(), 0, nil, mime, class, time.Now(), false, false, false, nil)
		if err != nil {
			return fmt.Errorf("%w: %w", errDefinitive, err)
		}
		doc.SetID(id)
		doc.SetNewPointer(vfs.Pointer{ExternalID: it.DocExternalID, Role: it.Role, AsOf: it.AsOf.UTC()})
		doc.CozyMetadata = vfs.NewCozyMetadata(inst.PageURL("/", nil))
		// Dated when the service read the state, not when the stack applies it:
		// a gesture of the person is what comes after.
		doc.CozyMetadata.CreatedAt, doc.CozyMetadata.UpdatedAt = it.AsOf, it.AsOf
		doc.CozyMetadata.CreatedByApp = b.App
		f, err := fs.CreateFile(doc, nil)
		if err == nil {
			err = f.Close()
		}
		if couchdb.IsConflictError(err) {
			// Another writer committed this pointer meanwhile.
			if held, err := r.heldBy(id, mime, it.DocExternalID); err != nil {
				return err
			} else if held == heldByThePointer {
				return completeByID(inst, id)
			}
		}
		if retried || !errors.Is(err, os.ErrExist) {
			return err
		}
		name = vfs.ConflictName(fs, dir.ID(), name, true)
	}
}

// personalPointerID is the ID for a new personal pointer of the document,
// drawn from it, or empty when the personal pointer already holds it. When the
// ID is held by another file (the pointer moved into a drive), the next one is
// drawn from the ID it replaces, so every writer still picks the same one.
func (r *ScopeResolver) personalPointerID(mime, docExternalID string) (string, error) {
	id := uuid.NewV5(pointerNamespace, mime+"\x00"+docExternalID).String()
	for range 16 {
		switch held, err := r.heldBy(id, mime, docExternalID); {
		case err != nil:
			return "", err
		case held == heldByThePointer:
			return "", nil
		case held == heldByNone:
			return id, nil
		}
		id = uuid.NewV5(pointerNamespace, mime+"\x00"+docExternalID+"\x00"+id).String()
	}
	return "", errors.New("no free ID for the personal pointer")
}

var pointerNamespace = uuid.Must(uuid.FromString("4f9c1d2e-6b3a-5c7d-8e9f-0a1b2c3d4e5f"))

type holder uint8

const (
	heldByNone holder = iota
	heldByThePointer
	heldByAnother
)

// heldBy tells which file holds the ID: the personal pointer of the document
// (or one in no known place), another file, or none.
func (r *ScopeResolver) heldBy(id, mime, docExternalID string) (holder, error) {
	var file vfs.FileDoc
	err := couchdb.GetDoc(r.inst, consts.Files, id, &file)
	if couchdb.IsNotFoundError(err) {
		return heldByNone, nil
	}
	if err != nil {
		return heldByNone, err
	}
	if file.Type != consts.FileType || !matchesTrustedDocument(&file, mime, docExternalID) {
		return heldByAnother, nil
	}
	if place, err := r.placementOf(&file); err != nil {
		return heldByNone, err
	} else if place == placeDrive {
		return heldByAnother, nil
	}
	return heldByThePointer, nil
}
