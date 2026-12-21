package sharingactivity

import (
	"errors"
	"os"
	"runtime"
	"time"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/feature"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/publiclink"
	"github.com/cozy/cozy-stack/model/settings"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

// WorkerFlush writes the counts of a sharing or link in the journal at the end
// of a window.
const WorkerFlush = "sharing-activity"

func init() {
	job.AddWorker(&job.WorkerConfig{
		WorkerType:   WorkerFlush,
		Concurrency:  runtime.NumCPU(),
		MaxExecCount: 5,
		Reserved:     true,
		Timeout:      5 * time.Minute,
		// 10, 20, 40 and 80 s, enough for a short outage of CouchDB.
		RetryDelay: 10 * time.Second,
		WorkerFunc: workFlush,
	})
}

// FlushMessage is the message of the sharing-activity jobs.
type FlushMessage struct {
	Via    Via    `json:"via"`
	Window string `json:"window"`
}

func workFlush(ctx *job.TaskContext) error {
	var msg FlushMessage
	if err := ctx.UnmarshalMessage(&msg); err != nil {
		return err
	}
	return flush(ctx.Instance, &msg)
}

// flush writes the rows of the window in the journal, and only then drops
// them, so that a retry finds the same rows.
func flush(inst *instance.Instance, msg *FlushMessage) error {
	st, ok := getStore()
	if !ok {
		return nil
	}
	via := viaKey(inst, msg.Via)
	rows, err := st.take(via, msg.Window)
	if err != nil {
		return err
	}
	if len(rows) > 0 {
		enabled, err := feature.EnabledStrict(inst, FlagEnabled)
		if err != nil {
			return err
		}
		if enabled {
			if err := writeActivity(inst, msg, rows); err != nil {
				return err
			}
		}
	}
	return st.drop(via, msg.Window)
}

// writeActivity writes the document of a window, with the rows whose action
// the owner wants to know. It writes none when no row is left, or when the
// notifications do not cover the sharing or link.
func writeActivity(inst *instance.Instance, msg *FlushMessage, rows []*Row) error {
	start, err := time.Parse(windowLayout, msg.Window)
	if err != nil {
		return err
	}
	prefs, err := settings.GetNotificationPreferences(inst)
	if err != nil {
		return err
	}
	var wanted []*Row
	for _, row := range rows {
		if prefs.Mail.Events[row.preference()] {
			wanted = append(wanted, row)
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	rootID, err := sharedRootID(inst, msg.Via)
	if err != nil || rootID == "" {
		return err
	}
	root, err := findItem(inst.VFS(), rootID)
	if err != nil || root == nil {
		return err
	}
	if err := completeFolders(inst.VFS(), wanted); err != nil {
		return err
	}
	err = couchdb.CreateNamedDocWithDB(inst, &Activity{
		DocID:       msg.Window + "-" + string(msg.Via.Type) + "-" + msg.Via.ID,
		Via:         msg.Via,
		WindowStart: start,
		SharedItem:  *root,
		Rows:        wanted,
	})
	// On a conflict, the flush has already run for this window.
	if err != nil && !couchdb.IsConflictError(err) {
		return err
	}
	return schedulePurge(inst)
}

// preference returns the switch of the notification preferences for the row.
func (r *Row) preference() string {
	switch r.Action {
	case capture.Opened:
		return settings.NotificationItemOpened
	case capture.Downloaded:
		return settings.NotificationItemDownloaded
	case capture.Updated:
		return settings.NotificationFileUpdated
	case capture.Created:
		if r.Target == consts.DirType {
			return settings.NotificationFolderCreated
		}
		return settings.NotificationFileCreated
	default:
		return ""
	}
}

// sharedRootID returns the root of the sharing or link. It is empty when there
// is nothing to notify: the sharing or link is gone, it is not a drive of this
// instance, or the link has no single root.
func sharedRootID(inst *instance.Instance, via Via) (string, error) {
	if via.Type == capture.ViaLink {
		p, err := permission.GetPermissionByIDIncludingExpired(inst, via.ID)
		if couchdb.IsNotFoundError(err) {
			return "", nil
		}
		return publiclink.RootID(p), err
	}
	s, err := sharing.FindSharing(inst, via.ID)
	if couchdb.IsNotFoundError(err) {
		return "", nil
	}
	if err != nil || !s.Drive || !s.Owner {
		return "", err
	}
	rootID, err := s.DriveRootID()
	if errors.Is(err, sharing.ErrDriveRootNotFound) {
		return "", nil
	}
	return rootID, err
}

// completeFolders sets the folders of the created files, as the events only
// have their identifiers.
func completeFolders(fs vfs.VFS, rows []*Row) error {
	folders := make(map[string]*Item)
	for _, row := range rows {
		if row.Action != capture.Created || row.Target != consts.FileType || row.Item == nil {
			continue
		}
		folder, ok := folders[row.Item.ID]
		if !ok {
			var err error
			if folder, err = findItem(fs, row.Item.ID); err != nil {
				return err
			}
			folders[row.Item.ID] = folder
		}
		row.Item = folder
	}
	return nil
}

// findItem returns nil when the file or folder no longer exists.
func findItem(fs vfs.VFS, id string) (*Item, error) {
	dir, file, err := fs.DirOrFileByID(id)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var item Item
	if dir != nil {
		item = newItem(capture.DirItem(dir))
	} else {
		item = newItem(capture.FileItem(file))
	}
	return &item, nil
}
