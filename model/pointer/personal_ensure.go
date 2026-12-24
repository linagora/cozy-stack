package pointer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"strconv"
	"strings"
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
	"github.com/cozy/cozy-stack/pkg/metadata"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/gofrs/uuid/v5"
	amqp "github.com/rabbitmq/amqp091-go"
)

func init() {
	rabbitmq.RegisterHandler(Queue, newCommandHandler)
}

func newCommandHandler(p messaging.Publisher) rabbitmq.Handler {
	return commandHandlerOf(config.GetConfig(), p)
}

func commandHandlerOf(conf *config.Config, p messaging.Publisher) rabbitmq.Handler {
	if !conf.PointerCommands {
		return nil
	}
	h := commandHandler{publisher: p, senders: map[string]config.PointerSender{}, workers: max(1, conf.PointerWorkers)}
	for _, sender := range conf.PointerSenders {
		mimes := make([]string, len(sender.Mimes))
		for i, mime := range sender.Mimes {
			mimes[i], _ = vfs.ExtractMimeAndClass(mime)
		}
		sender.Mimes = mimes
		h.senders[sender.User] = sender
	}
	return h
}

// commandHandler consumes the pointer commands of the side services.
type commandHandler struct {
	publisher messaging.Publisher
	// senders are the side services, by RabbitMQ user.
	senders map[string]config.PointerSender
	// workers is how many instances of a batch are applied at once.
	workers int
}

func (h commandHandler) Handle(ctx context.Context, d amqp.Delivery) error {
	// The broker refuses a user-id that is not the user of the connection.
	sender, ok := h.senders[d.UserId]
	if !ok || d.UserId == "" {
		return fmt.Errorf("%s: %w: %q is no pointer sender", d.RoutingKey, rabbitmq.ErrMalformed, d.UserId)
	}
	var err error
	switch d.RoutingKey {
	case RoutingKeyBatch:
		run := &batchRun{apps: map[string]string{}}
		err = handleBatch(d.Body, sender, instanceKey, h.workers, run.applyCommand)
	case RoutingKeyDescribe:
		err = describeDrive(ctx, h.publisher, sender, d.Body)
	default:
		return malformed("routing key %s is not handled", d.RoutingKey)
	}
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
// An unknown instance is keyed by its own domain, as its items are refused
// anyway; any other failure is returned, and the batch is applied in one group.
func instanceKey(domain string) (string, error) {
	return instanceKeyFrom(domain, lifecycle.GetInstance)
}

func instanceKeyFrom(domain string, get func(string) (*instance.Instance, error)) (string, error) {
	inst, err := get(domain)
	if errors.Is(err, instance.ErrNotFound) || errors.Is(err, instance.ErrIllegalDomain) {
		return domain, nil
	}
	if err != nil {
		return "", err
	}
	return inst.Domain, nil
}

// batchRun keeps what the items of a batch read on their instance.
type batchRun struct {
	mu sync.Mutex
	// apps is the app of the pointers, by instance.
	apps map[string]string
}

// resolver reads the drive roots and the folders again for each command: a
// folder moved, or a drive made, between two items changes the scope.
func (r *batchRun) resolver(inst *instance.Instance) (*ScopeResolver, error) {
	return NewScopeResolver(inst)
}

func (r *batchRun) applyCommand(b *Batch, it *BatchItem) error {
	inst, err := lifecycle.GetInstance(it.Instance)
	if errors.Is(err, instance.ErrNotFound) || errors.Is(err, instance.ErrIllegalDomain) {
		log.WithDomain(it.Instance).Warnf("%s refused: unknown instance", it.Op)
		return fmt.Errorf("%w: unknown instance", errDefinitive)
	}
	if err != nil {
		return err
	}
	if inst.Blocked || inst.Deleting {
		log.WithDomain(inst.Domain).Warnf("%s refused: blocked or deleted instance", it.Op)
		return fmt.Errorf("%w: blocked or deleted instance", errDefinitive)
	}
	if it.Scope == ScopeDrive {
		err = r.applyDrive(inst, b, it)
	} else if isCreationFromDrive(it) {
		err = r.applyCreationFromDrive(inst, b, it)
	} else {
		err = r.applyPersonal(inst, b, it)
	}
	if errors.Is(err, errDefinitive) {
		log.WithDomain(inst.Domain).Warnf("%s refused: %s", it.Op, err)
	} else if err != nil {
		log.WithDomain(inst.Domain).Errorf("%s failed: %s", it.Op, err)
	}
	return err
}

// applyPersonal applies a command on the personal pointers of a document, or
// a sync of all of them, for the app whose manifest declares the pointers of
// the batch. A command older than the last sync, or than the last command
// applied to a pointer, changes nothing to it.
func (r *batchRun) applyPersonal(inst *instance.Instance, b *Batch, it *BatchItem) error {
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

	resolver, err := r.resolver(inst)
	if err != nil {
		return err
	}
	mark, err := readSyncMark(inst, b.Mime)
	if err != nil {
		return err
	}
	if it.AsOf.Before(mark) {
		return nil
	}
	if it.Op == OpSync {
		return r.applySync(inst, resolver, b, it, slug)
	}
	files, err := resolver.PersonalPointers(b.Mime, it.DocExternalID)
	if err != nil {
		return err
	}
	if it.Op == OpRemove {
		// The person lost the document: none of their pointers stays, and an
		// older ensure delivered later does not bring one back.
		for _, file := range files {
			if !file.Pointer.AsOf.After(it.AsOf) {
				if err := removePointer(inst, file); err != nil {
					return err
				}
			}
		}
		return writeTombstone(inst, b.Mime, it.DocExternalID, it.AsOf)
	}
	file := pick(files)
	if file != nil && file.Pointer.AsOf.After(it.AsOf) {
		return nil
	}
	restores := it.Op == OpRestore || (it.Op == OpEnsure && it.Trashed != nil && !*it.Trashed)
	if file != nil && file.Trashed && restores {
		// Decided on the pointer as it is now: a person may have restored it
		// since the listing.
		if file, err = inst.VFS().FileByID(file.ID()); err != nil {
			return err
		}
	}
	// A restore refused as older than a gesture of the person makes no folder.
	if file != nil && file.Trashed && restores && !changedSince(file, it.AsOf) {
		if err := restoreOutOfDrives(inst, resolver, slug, file); err != nil {
			return err
		}
	}
	switch it.Op {
	case OpEnsure:
		if file != nil && !file.Trashed {
			if err := completeFile(inst, file); err != nil {
				return err
			}
			// Read again: a completion writes a new revision.
			if file, err = inst.VFS().FileByID(file.ID()); err != nil {
				return err
			}
		}
		if file != nil {
			return updatePointer(inst, b, it, file)
		}
		if it.OnlyIfExists || (it.Trashed != nil && *it.Trashed) {
			return nil
		}
		return r.createIfNone(inst, resolver, b, it, slug)
	case OpTrash, OpRestore:
		if file == nil {
			return nil
		}
		trashed := it.Op == OpTrash
		// The name without the suffix of the trash: a restore asks for no
		// rename, but a name taken meanwhile gets the suffix of the stack.
		return updatePointer(inst, b, &BatchItem{Op: OpEnsure, DocExternalID: it.DocExternalID, Name: vfs.StripConflictSuffix(file.DocName),
			Role: file.Pointer.Role, Trashed: &trashed, AsOf: it.AsOf}, file)
	}
	return fmt.Errorf("%w: unknown op %q", errDefinitive, it.Op)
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

// restoreOutOfDrives sends the restore of a personal pointer to the folder of
// the app when the folder it would be restored in, the one it was trashed
// from or the one of the trashed folder it went with, is in a shared drive
// now, or cannot be told: the members of the drive would see the title.
func restoreOutOfDrives(inst *instance.Instance, resolver *ScopeResolver, slug string, file *vfs.FileDoc) error {
	destination, err := restoreDestination(inst.VFS(), file)
	if err != nil {
		return err
	}
	inDrive := destination == ""
	if !inDrive {
		inDrive, err = inADrive(inst.VFS(), resolver, destination)
		if err != nil {
			return err
		}
	}
	if !inDrive {
		return nil
	}
	folder, err := EnsureFolder(inst, slug)
	if errors.Is(err, errUnsafeFolder) || errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%w: no folder for the pointers of %s: %w", errDefinitive, slug, err)
	}
	if err != nil {
		return err
	}
	file.RestorePath = folder.Fullpath
	return nil
}

// restoreDestination is the path of the folder vfs.RestoreFile would restore
// the file in, or empty when it cannot be told.
func restoreDestination(fs vfs.VFS, file *vfs.FileDoc) (string, error) {
	if file.RestorePath != "" && !vfs.IsInTrash(file.RestorePath) {
		return file.RestorePath, nil
	}
	name, err := file.Path(fs)
	if err != nil {
		return "", err
	}
	rest, found := strings.CutPrefix(name, vfs.TrashDirName+"/")
	root, below, nested := strings.Cut(rest, "/")
	if !found || !nested {
		return "", nil
	}
	dir, err := fs.DirByPath(vfs.TrashDirName + "/" + root)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if dir.RestorePath == "" || vfs.IsInTrash(dir.RestorePath) {
		return "", nil
	}
	return path.Join(dir.RestorePath, dir.DocName, path.Dir(below)), nil
}

// inADrive tells if a folder, or the closest one of its ancestors that
// exists, is in a shared drive the instance owns.
func inADrive(fs vfs.VFS, resolver *ScopeResolver, name string) (bool, error) {
	for {
		dir, err := fs.DirByPath(name)
		if errors.Is(err, os.ErrNotExist) && name != "/" {
			name = path.Dir(name)
			continue
		}
		if err != nil {
			return false, err
		}
		drives, err := resolver.roots.DriveIDsContaining(dir.ID())
		if err != nil {
			return true, nil
		}
		return len(drives) > 0, nil
	}
}

// createIfNone creates the personal pointer of an ensure, unless the instance
// holds one (in no known place, or live in a drive it owns), or the document
// was removed after the ensure was read.
func (r *batchRun) createIfNone(inst *instance.Instance, resolver *ScopeResolver, b *Batch, it *BatchItem, slug string) error {
	if removed, err := removedAfter(inst, b.Mime, it.DocExternalID, it.AsOf); err != nil || removed {
		return err
	}
	if exists, err := resolver.HasPersonalPointer(b.Mime, it.DocExternalID); err != nil || exists {
		return err
	}
	// The person owns the drives of the instance and sees their pointers: one
	// she put there stands for her personal pointer.
	if held, err := resolver.HoldsInADrive(b.Mime, it.DocExternalID); err != nil || held {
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

// removePointer destroys an empty pointer without versions. A file given a
// content, now or before, keeps it, and only loses its identity: nothing a
// person wrote is lost. The VFS refuses to destroy a file changed since it
// was read.
func removePointer(inst *instance.Instance, file *vfs.FileDoc) error {
	versions, err := vfs.VersionsFor(inst, file.ID())
	if err != nil {
		return err
	}
	if file.ByteSize == 0 && len(versions) == 0 {
		return inst.VFS().DestroyFile(file)
	}
	file.SetNewPointer(vfs.Pointer{})
	_, err = vfs.ModifyFileMetadata(inst.VFS(), file, &vfs.DocPatch{})
	return err
}

// updatePointer brings an existing pointer to an ensure: in or out of the
// trash, its name (the name follows the title in the app) and role, and the
// asOf of the command, so that an older command finds it. A redelivery of the
// same command writes nothing.
func updatePointer(inst *instance.Instance, b *Batch, it *BatchItem, file *vfs.FileDoc) error {
	identity := vfs.Pointer{ExternalID: it.DocExternalID, Role: it.Role, AsOf: it.AsOf.UTC()}
	// A trash or a restore made in Drive since the service read wins: its own
	// event brings the service in step.
	trash := it.Trashed != nil && *it.Trashed != file.Trashed && !changedSince(file, it.AsOf)
	rename := !file.Trashed && !trash && !sameTitle(file.DocName, it.Name)
	if !trash && !rename && *file.Pointer == identity {
		return nil
	}
	fs := inst.VFS()
	var err error
	if trash {
		markWrite(inst, b, file, identity)
		if !file.Trashed {
			// Dated like the other writes of the stack: when the service read it.
			at := it.AsOf.UTC()
			file.CozyMetadata.TrashedAt = &at
		}
		if file.Trashed {
			file, err = vfs.RestoreFile(fs, file)
		} else {
			file, err = vfs.TrashFile(fs, file)
		}
		if err != nil || file.Trashed || sameTitle(file.DocName, it.Name) {
			return err
		}
	}
	patch := &vfs.DocPatch{}
	if !sameTitle(file.DocName, it.Name) && !file.Trashed {
		name := it.Name
		if taken, err := fs.GetIndexer().DirChildExists(file.DirID, name); err != nil {
			return err
		} else if taken {
			name = vfs.ConflictName(fs, file.DirID, name, true)
		}
		patch.Name = &name
	}
	markWrite(inst, b, file, identity)
	_, err = vfs.ModifyFileMetadata(fs, file, patch)
	return err
}

// changedSince tells if a person or a client of the files API changed the
// file after the time: the routes date cozyMetadata.updatedAt, and the stack
// dates its own writes with the asOf of their command.
func changedSince(file *vfs.FileDoc, at time.Time) bool {
	return file.CozyMetadata != nil && file.CozyMetadata.UpdatedAt.After(at)
}

// markWrite gives the next update of the file its pointer identity, and names
// the sender in it, so the consumers of the file events tell its writes from
// the ones of a person.
func markWrite(inst *instance.Instance, b *Batch, file *vfs.FileDoc, identity vfs.Pointer) {
	file.SetNewPointer(identity)
	if file.CozyMetadata == nil {
		file.CozyMetadata = vfs.NewCozyMetadata(inst.PageURL("/", nil))
	}
	file.CozyMetadata.UpdatedByApp(&metadata.UpdatedByAppEntry{Slug: b.App, Date: time.Now(), Instance: inst.PageURL("/", nil)})
}

// pick is the pointer a command on the document changes: out of the trash
// first, then the first one made.
func pick(files []*vfs.FileDoc) *vfs.FileDoc {
	var best *vfs.FileDoc
	for _, f := range files {
		if best == nil || (best.Trashed && !f.Trashed) ||
			(best.Trashed == f.Trashed && f.CreatedAt.Before(best.CreatedAt)) {
			best = f
		}
	}
	return best
}

// sameTitle tells if a file name is the wanted one, or the wanted one with the
// suffix the stack adds when a name is taken: "A (2).docs-note" for "A.docs-note".
func sameTitle(name, wanted string) bool {
	if name == wanted {
		return true
	}
	ext := path.Ext(wanted)
	rest, found := strings.CutPrefix(name, strings.TrimSuffix(wanted, ext)+" (")
	if !found {
		return false
	}
	number, found := strings.CutSuffix(rest, ")"+ext)
	n, err := strconv.Atoi(number)
	return found && err == nil && n > 1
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
	mime, _ := vfs.ExtractMimeAndClass(b.Mime)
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
	_, err = writePointer(inst, b, it, dir, id, func() (bool, error) {
		held, err := r.heldBy(id, mime, it.DocExternalID)
		return held == heldByThePointer, err
	})
	return err
}

// writePointer writes an empty pointer file of this ID in the folder, with
// its server-owned identity, and returns it. A name taken in the folder gets
// a suffix. On a conflict on the ID, written tells if another writer already
// wrote this pointer: nothing is returned then.
func writePointer(inst *instance.Instance, b *Batch, it *BatchItem, dir *vfs.DirDoc, id string, written func() (bool, error)) (*vfs.FileDoc, error) {
	fs := inst.VFS()
	mime, class := vfs.ExtractMimeAndClass(b.Mime)
	name := it.Name
	for retried := false; ; retried = true {
		doc, err := vfs.NewFileDoc(name, dir.ID(), 0, nil, mime, class, time.Now(), false, false, false, nil)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errDefinitive, err)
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
		if err == nil {
			return doc, nil
		}
		if couchdb.IsConflictError(err) {
			// Another writer committed this pointer meanwhile: its storage may
			// still be missing.
			if done, err := written(); err != nil {
				return nil, err
			} else if done {
				return nil, completeByID(inst, id)
			}
		}
		if retried || !errors.Is(err, os.ErrExist) {
			return nil, err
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
