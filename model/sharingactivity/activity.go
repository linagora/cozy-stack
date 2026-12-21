// Package sharingactivity keeps a journal of what people do in the shared
// drives and on the public links of an instance, so that its owner can be
// notified. See docs/adr/016-adr-drive-notifications.md.
package sharingactivity

import (
	"slices"
	"time"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/feature"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

// FlagEnabled turns on the notifications of the activity on what an instance
// shares.
const FlagEnabled = "drive.sharing-activity.enabled"

// defaultWindow is how long the actions are grouped, unless the context sets
// drive_activity.journal_window.
const defaultWindow = 5 * time.Minute

// flushMargin is added to the window before its flush: the scheduler can fire
// a trigger up to a second early, and an action counted after the flush would
// be lost.
const flushMargin = 2 * time.Second

// Activity is a document of the journal: what people did through one sharing
// or one link during one window. Its identifier starts with the time of the
// window, so that the documents are sorted by time.
type Activity struct {
	DocID       string    `json:"_id,omitempty"`
	DocRev      string    `json:"_rev,omitempty"`
	Via         Via       `json:"via"`
	WindowStart time.Time `json:"window_start"`
	// SharedItem is the root of the sharing or of the link.
	SharedItem Item   `json:"shared_item"`
	Rows       []*Row `json:"rows"`
}

// ID implements the couchdb.Doc interface.
func (a *Activity) ID() string { return a.DocID }

// Rev implements the couchdb.Doc interface.
func (a *Activity) Rev() string { return a.DocRev }

// DocType implements the couchdb.Doc interface.
func (a *Activity) DocType() string { return consts.SharingsActivity }

// SetID implements the couchdb.Doc interface.
func (a *Activity) SetID(id string) { a.DocID = id }

// SetRev implements the couchdb.Doc interface.
func (a *Activity) SetRev(rev string) { a.DocRev = rev }

// Clone implements the couchdb.Doc interface.
func (a *Activity) Clone() couchdb.Doc {
	cloned := *a
	cloned.Rows = slices.Clone(a.Rows)
	return &cloned
}

// Via is the sharing or the link that the actions go through.
type Via struct {
	Type capture.ViaType `json:"type"`
	ID   string          `json:"id"`
}

// Row is what one actor did on one item.
type Row struct {
	Actor  Actor          `json:"actor"`
	Action capture.Action `json:"action"`
	// Target is the type of what the action was done on, consts.FileType or
	// consts.DirType. It is not always the one of the item.
	Target string `json:"target"`
	// Item is the folder that holds them for the created files. It is nil for
	// the actions over the limit of the window, and when this folder is gone.
	Item *Item `json:"item,omitempty"`
	// Count stays at 1 for the files opened and updated, as a person who reads
	// or types makes many requests. It adds up over the limit of the window,
	// where the items are not known.
	Count  int       `json:"count"`
	LastAt time.Time `json:"last_at"`
	// Names are those of the first created files.
	Names []string `json:"names,omitempty"`
}

// Actor is who acts. The owner of the instance never has a row.
type Actor struct {
	Name      string `json:"name"`
	Email     string `json:"email"`
	Domain    string `json:"domain"`
	Anonymous bool   `json:"anonymous"`
}

// Item is a file or a folder.
type Item struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	Name  string `json:"name"`
	DirID string `json:"dir_id"`
	Mime  string `json:"mime"`
	Class string `json:"class"`
}

func init() {
	capture.Register(wantsEvent, consumeEvent)
}

func wantsEvent(e capture.Event) bool {
	switch e.Action {
	case capture.Created, capture.Updated, capture.Opened, capture.Downloaded:
		return !e.Actor.Owner && e.Via.Type != ""
	default:
		return false
	}
}

// consumeEvent counts the action in the open window of the sharing or link. The
// first one of a window also schedules its flush.
func consumeEvent(inst *instance.Instance, e capture.Event) {
	// The owner of an organization drive is not a person.
	if inst.IsOrganizationInstance() {
		return
	}
	st, ok := getStore()
	if !ok {
		return
	}
	log := inst.Logger().WithNamespace("sharing-activity")
	// Unlike Enabled, it reads the global settings in CouchDB only when no
	// source before them sets the flag.
	enabled, err := feature.EnabledStrict(inst, FlagEnabled)
	if err != nil {
		log.Warnf("Cannot read the flag %s: %s", FlagEnabled, err)
	}
	if !enabled {
		return
	}
	via := Via{Type: e.Via.Type, ID: e.Via.ID}
	length := windowOf(inst)
	window, opened, err := st.open(viaKey(inst, via), formatWindow(e.Time), length)
	if err != nil {
		log.Warnf("Cannot open a window for %s %s: %s", via.Type, via.ID, err)
		return
	}
	if opened {
		if err := scheduleFlush(inst, via, window, length); err != nil {
			log.Warnf("Cannot schedule the flush of %s %s: %s", via.Type, via.ID, err)
			// The next action opens a window again, and retries.
			if err := st.release(viaKey(inst, via), window); err != nil {
				log.Warnf("Cannot release the window of %s %s: %s", via.Type, via.ID, err)
			}
			return
		}
	}
	if err := st.count(viaKey(inst, via), window, newRow(e), length); err != nil {
		log.Warnf("Cannot count an action on %s %s: %s", via.Type, via.ID, err)
	}
}

func newRow(e capture.Event) *Row {
	item := newItem(e.Item)
	row := &Row{
		Actor: Actor{
			Name:      e.Actor.Name,
			Email:     e.Actor.Email,
			Domain:    e.Actor.Domain,
			Anonymous: e.Actor.Anonymous,
		},
		Action: e.Action,
		Target: e.Item.Type,
		Item:   &item,
		Count:  1,
		LastAt: e.Time.UTC(),
	}
	if e.Action == capture.Created && e.Item.Type == consts.FileType {
		// The flush completes the folder, as the event has only its identifier.
		row.Item = &Item{ID: e.Item.DirID, Type: consts.DirType}
		row.Names = []string{e.Item.Name}
	}
	return row
}

func newItem(item capture.Item) Item {
	return Item{
		ID:    item.ID,
		Type:  item.Type,
		Name:  item.Name,
		DirID: item.DirID,
		Mime:  item.Mime,
		Class: item.Class,
	}
}

func windowOf(inst *instance.Instance) time.Duration {
	settings, _ := inst.SettingsContext()
	cfg, _ := settings["drive_activity"].(map[string]interface{})
	w, _ := cfg["journal_window"].(string)
	if d, err := time.ParseDuration(w); err == nil && d > 0 {
		return d
	}
	return defaultWindow
}

func scheduleFlush(inst *instance.Instance, via Via, window string, length time.Duration) error {
	msg, err := job.NewMessage(&FlushMessage{Via: via, Window: window})
	if err != nil {
		return err
	}
	t, err := job.NewTrigger(inst, job.TriggerInfos{
		Type:       "@in",
		WorkerType: WorkerFlush,
		Arguments:  (length + flushMargin).String(),
	}, msg)
	if err != nil {
		return err
	}
	return job.System().AddTrigger(t)
}

func viaKey(inst *instance.Instance, via Via) string {
	return inst.DBPrefix() + "/" + string(via.Type) + "/" + via.ID
}

// windowLayout has a fixed length, so that the windows sort by time.
const windowLayout = "20060102T150405.000Z"

func formatWindow(start time.Time) string {
	return start.UTC().Format(windowLayout)
}
