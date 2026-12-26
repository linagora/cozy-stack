// Package pointer applies the commands of a side service on the pointers of
// the instances: the files that stand for a document of another app
// (`metadata.externalId`). It is the only writer of those files on behalf of
// a service: no admin token leaves the stack.
package pointer

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
)

var log = logger.WithNamespace("pointer")

// RoutingKeyBatch is the routing key of a batch of commands, on the drive
// exchange.
const RoutingKeyBatch = "drive.pointer.batch"

// RoutingKeyDescribe asks the owner of a shared drive to publish its state.
const RoutingKeyDescribe = "drive.sharing.describe"

// Queue is the queue of the commands on the drive exchange.
const Queue = "stack.drive.pointers"

// MaxItems is the largest batch.
const MaxItems = 200

const maxBatchBytes = 16 * 1024 * 1024

// Operation is the action a batch item requests for its pointers.
type Operation string

const (
	OpEnsure  Operation = "ensure"
	OpRemove  Operation = "remove"
	OpTrash   Operation = "trash"
	OpRestore Operation = "restore"
	OpSync    Operation = "sync"
)

// ScopePersonal is the scope of a sync: the pointers of the app on the
// instance, outside the shared drives it owns.
const ScopePersonal = "personal"

// ScopeDrive limits document lookup to shared drives owned by the instance.
// A fileId selects the exact file instead. Otherwise an explicit scope wins,
// then a member implies drive scope, then an ensure uses its dirId if present.
// All other single-document lookups default to personal space.
const ScopeDrive = "drive"

// MaxWanted is the largest wanted state of a sync.
const MaxWanted = 10000

// Batch is the payload of drive.pointer.batch: commands on the pointers of
// any instances, applied one by one.
type Batch struct {
	// App is the slug written in cozyMetadata, so the consumers of the file
	// events recognize the writes of the service.
	App string `json:"app"`
	// Mime is the type of the pointers.
	Mime string `json:"mime"`
	// Folder is optional and not read for placement: without a dirId, a new
	// pointer goes to the magic folder of the app that declares its mime type.
	Folder string      `json:"folder"`
	Items  []BatchItem `json:"items"`
}

// BatchItem is one command on the pointer of a document on an instance.
type BatchItem struct {
	Op            Operation `json:"op"`
	Instance      string    `json:"instance"`
	DocExternalID string    `json:"externalId"`
	// FileID names a pointer file, when the instance may hold another one for
	// the document (a file just moved there).
	FileID string `json:"fileId,omitempty"`
	Name   string `json:"name,omitempty"`
	Role   string `json:"role,omitempty"`
	DirID  string `json:"dirId,omitempty"`
	// RefusedDirID, on the ensure that moves a fileId back to its dirId, is
	// the folder the refused move put it in: a pointer moved on since stays.
	RefusedDirID string `json:"refusedDirId,omitempty"`
	// MemberHost is the host of the member's Cozy instance (e.g. alice.example.net).
	// With DirID, an ensure targets the shared drive only if the member can write to it.
	MemberHost          string               `json:"member,omitempty"`
	FallbackDestination *FallbackDestination `json:"fallback,omitempty"`
	// OnlyIfExists makes an ensure update the matching pointer file in Drive
	// without creating one if no match is found.
	OnlyIfExists bool `json:"onlyIfExists,omitempty"`
	// Trashed, on an ensure, puts the existing pointer in the trash or takes it
	// out; nil leaves it where it is.
	Trashed *bool `json:"trashed,omitempty"`
	// AsOf is when the service read the state this command brings: an older
	// command than the last one applied to the pointer changes nothing.
	AsOf time.Time `json:"asOf"`
	// Proof, on an ensure with a dirId, is told by the event of the creation of
	// the file in that folder, and by no other. It is not stored on the file.
	Proof string `json:"proof,omitempty"`
	// Scope and Wanted are the state a sync brings: every pointer of the scope
	// not in Wanted goes. On another item, Scope tells where to look for the
	// pointer when it has no fileId.
	Scope  string   `json:"scope,omitempty"`
	Wanted []Wanted `json:"wanted,omitempty"`
}

// Wanted is a pointer a sync keeps or creates.
type Wanted struct {
	DocExternalID string `json:"externalId"`
	Name          string `json:"name"`
	Role          string `json:"role,omitempty"`
	OnlyIfExists  bool   `json:"onlyIfExists,omitempty"`
	Trashed       *bool  `json:"trashed,omitempty"`
}

// FallbackDestination names the personal instance and folder used when the
// shared drive refuses the member.
type FallbackDestination struct {
	Instance string `json:"instance"`
	Folder   string `json:"folder"`
}

// ParseBatch decodes a batch. Its errors wrap rabbitmq.ErrMalformed, since a
// redelivery cannot fix them. The items are checked one by one when applied.
func ParseBatch(body []byte) (*Batch, error) {
	if len(body) > maxBatchBytes {
		return nil, malformed("body exceeds %d bytes", maxBatchBytes)
	}
	var b Batch
	if err := json.Unmarshal(body, &b); err != nil {
		return nil, malformed("%s", err)
	}
	b.App = strings.TrimSpace(b.App)
	b.Mime = strings.TrimSpace(b.Mime)
	b.Folder = trimFolder(b.Folder)
	switch {
	case b.App == "":
		return nil, malformed("missing app")
	case b.Mime == "":
		return nil, malformed("missing mime")
	case len(b.Items) == 0:
		return nil, malformed("no items")
	case len(b.Items) > MaxItems:
		return nil, malformed("%d items, at most %d", len(b.Items), MaxItems)
	}
	return &b, nil
}

// check tells why an item cannot be applied, or nil.
func (it *BatchItem) check(b *Batch) error {
	it.Instance = strings.TrimSpace(it.Instance)
	it.DocExternalID = strings.TrimSpace(it.DocExternalID)
	it.FileID = strings.TrimSpace(it.FileID)
	it.DirID = strings.TrimSpace(it.DirID)
	it.Name = strings.TrimSpace(it.Name)
	switch {
	case it.Instance == "":
		return fmt.Errorf("missing instance")
	case it.DocExternalID == "" && it.Op != OpSync:
		return fmt.Errorf("missing externalId")
	case strings.HasPrefix(it.FileID, "_"):
		return fmt.Errorf("invalid fileId")
	case strings.HasPrefix(it.DirID, "_"):
		return fmt.Errorf("invalid dirId")
	case it.AsOf.IsZero():
		return fmt.Errorf("missing asOf")
	case it.AsOf.UTC().Year() < 1 || it.AsOf.UTC().Year() > 9999:
		// The stored RFC 3339 timestamp must round-trip in UTC.
		return fmt.Errorf("asOf %s out of range", it.AsOf)
	case it.AsOf.After(time.Now().Add(MaxAsOfSkew)):
		return fmt.Errorf("asOf %s ahead of the clock", it.AsOf)
	}
	if it.FallbackDestination != nil {
		// A fallback instance is required only if the fallback is used.
		it.FallbackDestination.Instance = strings.TrimSpace(it.FallbackDestination.Instance)
		it.FallbackDestination.Folder = trimFolder(it.FallbackDestination.Folder)
		if !validFolder(it.FallbackDestination.Folder) {
			return fmt.Errorf("invalid fallback folder %q", it.FallbackDestination.Folder)
		}
	}
	// Checked as it is used: the batch is shared by the instances applied in
	// parallel, ParseBatch trimmed it and nothing writes it here
	folder := b.Folder
	if folder != "" && !validFolder(folder) {
		return fmt.Errorf("invalid folder %q", b.Folder)
	}
	if it.Op != OpSync && it.Scope != "" && it.Scope != ScopePersonal && it.Scope != ScopeDrive {
		return fmt.Errorf("unknown scope %q", it.Scope)
	}
	switch it.Op {
	case OpSync:
		if it.Scope != ScopePersonal {
			return fmt.Errorf("unknown scope %q", it.Scope)
		}
		if len(it.Wanted) > MaxWanted {
			return fmt.Errorf("%d wanted, at most %d", len(it.Wanted), MaxWanted)
		}
		// A document named twice keeps its first entry
		seen := make(map[string]bool, len(it.Wanted))
		kept := it.Wanted[:0]
		duplicates := 0
		for _, w := range it.Wanted {
			w.DocExternalID = strings.TrimSpace(w.DocExternalID)
			w.Name = strings.TrimSpace(w.Name)
			if w.DocExternalID == "" || vfs.CheckFileName(w.Name) != nil {
				return fmt.Errorf("invalid wanted %q %q", w.DocExternalID, w.Name)
			}
			if seen[w.DocExternalID] {
				duplicates++
				continue
			}
			seen[w.DocExternalID] = true
			kept = append(kept, w)
		}
		it.Wanted = kept
		if duplicates > 0 {
			log.WithDomain(it.Instance).Warnf("sync: ignored %d duplicate wanted entries (kept first occurrences)", duplicates)
		}
	case OpEnsure:
		// Without dirId, the app of the pointers declares their folder: the
		// folder of the batch is not needed.
		if vfs.CheckFileName(it.Name) != nil {
			return fmt.Errorf("invalid name %q", it.Name)
		}
	case OpRemove, OpTrash, OpRestore:
	default:
		return fmt.Errorf("unknown op %q", it.Op)
	}
	return nil
}

// MaxAsOfSkew is how far ahead of the clock of the stack an asOf may be: the
// clocks of the service and of the stack are not the same.
const MaxAsOfSkew = 5 * time.Minute

// validFolder tells if a folder is one name under the root, and no folder of
// the system (the trash, the apps). Without invisible characters: CouchDB
// ignores them when it compares a path, and would find another folder.
func validFolder(name string) bool {
	if !utf8.ValidString(name) || strings.ContainsFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) {
		return false
	}
	return vfs.CheckFileName(name) == nil && strings.TrimSpace(name) == name && !strings.HasPrefix(name, ".cozy_")
}

// trimFolder takes the spaces and the slashes around a folder, in any order.
func trimFolder(name string) string {
	return strings.TrimFunc(name, func(r rune) bool { return r == '/' || unicode.IsSpace(r) })
}

func malformed(format string, args ...any) error {
	return fmt.Errorf("%s: %w: %s", RoutingKeyBatch, rabbitmq.ErrMalformed, fmt.Sprintf(format, args...))
}
