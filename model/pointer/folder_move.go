package pointer

import (
	"errors"
	"os"
	"runtime"
	"slices"
	"time"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/couchdb/mango"
	"github.com/gofrs/uuid/v5"
)

// WorkerFolderMoves tells the app of each pointer under a folder that changed
// drive, moved into or out of a drive, or made a drive.
const WorkerFolderMoves = "pointer-folder-moves"

func init() {
	job.AddWorker(&job.WorkerConfig{
		WorkerType:   WorkerFolderMoves,
		Concurrency:  runtime.NumCPU(),
		MaxExecCount: 5,
		Reserved:     true,
		Timeout:      time.Minute,
		RetryDelay:   10 * time.Second,
		WorkerFunc:   workFolderMove,
	})
}

// folderMove is the message of a folder job: the folder, the drive it was in
// before the gesture, who did it and when, and where the reading of its tree
// stands.
type folderMove struct {
	DirID     string         `json:"dir_id"`
	FromDrive string         `json:"from_drive,omitempty"`
	Origin    capture.Origin `json:"origin"`
	At        time.Time      `json:"at"`
	// Action is the trash or the restore of the folder, empty for a move.
	Action capture.Action `json:"action,omitempty"`
	// Gesture names the move: the events of a page keep their IDs on a retry.
	Gesture string `json:"gesture"`
	// Reading holds a cursor per folder from the root down to the one being
	// read, one per level of the tree.
	Reading []readCursor `json:"reading,omitempty"`
}

// readCursor is where the reading of the children of a folder stands: the
// last child read, by ID.
type readCursor struct {
	DirID string `json:"dir_id"`
	After string `json:"after,omitempty"`
}

// DriveAbove is the closest shared drive the instance owns that holds the
// folder, the folder itself included, or empty for none. It tells false for
// a folder in no known place, whose drive cannot be told, and without
// pointers.commands, when no move is told: the sharings are not read then.
func DriveAbove(inst *instance.Instance, dirID string) (string, bool, error) {
	if !config.GetConfig().PointerCommands {
		return "", false, nil
	}
	roots, err := sharing.LoadOwnedDriveRoots(inst)
	if couchdb.IsNoDatabaseError(err) {
		return "", true, nil
	}
	if err != nil {
		return "", false, err
	}
	id, err := roots.ClosestDriveIDContaining(dirID)
	if inNoKnownPlace(err) {
		return "", false, nil
	}
	return id, err == nil, err
}

// TellFolderMove pushes the job that tells the app of each pointer under the
// folder, when the folder no longer is in the drive it was in. Nothing is
// pushed without pointers.commands, as only an app that sends commands can
// answer a move.
func TellFolderMove(inst *instance.Instance, dirID, fromDrive string, origin capture.Origin, at time.Time) error {
	if !config.GetConfig().PointerCommands {
		return nil
	}
	gesture, err := uuid.NewV7()
	if err != nil {
		return err
	}
	return pushFolderMove(inst, &folderMove{DirID: dirID, FromDrive: fromDrive, Origin: origin, At: at.UTC(), Gesture: gesture.String()})
}

func pushFolderMove(inst *instance.Instance, m *folderMove) error {
	raw, err := job.NewMessage(m)
	if err != nil {
		return err
	}
	_, err = job.System().PushJob(inst, &job.JobRequest{WorkerType: WorkerFolderMoves, Message: raw})
	return err
}

// workFolderMove reads a page of the tree of the folder, the subfolders and
// pointers of each folder by ID, pushes the event of the pointers, and
// hands the rest to the next job. The drives are read when the job runs; a
// pointer in a drive inside the folder keeps its drive and is not told.
func workFolderMove(ctx *job.TaskContext) error {
	var m folderMove
	if err := ctx.UnmarshalMessage(&m); err != nil {
		return err
	}
	inst := ctx.Instance
	dir, err := inst.VFS().DirByID(m.DirID)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	tell, err := folderTeller(inst, &m, dir)
	if err != nil || tell == nil {
		return err
	}
	return walkFolder(inst, &m, tell)
}

// folderTeller is what a folder job pushes for each file of the tree: the
// event of a pointer in the trash with its folder, or out of it with its
// folder, or moved with its folder to another drive. It is nil when the
// folder no longer is in another drive than the one it left, or went to the
// trash again after the trash the job tells: that later gesture tells it.
func folderTeller(inst *instance.Instance, m *folderMove, dir *vfs.DirDoc) (func(*vfs.FileDoc) error, error) {
	if m.Action == capture.Trashed || m.Action == capture.Restored {
		trashed := m.Action == capture.Trashed
		// The event of a gesture is dated after its write, trashedAt before.
		if trashed && dateOfTrash(dir.CozyMetadata, dir.UpdatedAt).After(m.At) {
			return nil, nil
		}
		return func(file *vfs.FileDoc) error {
			if file.Trashed != trashed || file.Pointer == nil || !matchesTrustedDocument(file, file.Mime, file.Pointer.ExternalID) {
				return nil
			}
			return pushFolderTrash(inst, m, file)
		}, nil
	}
	resolver, err := NewScopeResolver(inst)
	if couchdb.IsNoDatabaseError(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	to, err := resolver.roots.ClosestDriveIDContaining(dir.ID())
	if inNoKnownPlace(err) || (err == nil && to == m.FromDrive) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	driveName := ""
	if to != "" {
		s, err := sharing.FindSharing(inst, to)
		if err != nil {
			return nil, err
		}
		driveName = s.Description
	}
	return func(file *vfs.FileDoc) error {
		if told, err := toldWithFolder(resolver, to, file); err != nil || !told {
			return err
		}
		return pushFolderEvent(inst, m, file, to, driveName)
	}, nil
}

// walkFolder reads a page of the tree of the folder, the subfolders and
// pointers of each folder by ID, calls tell on each pointer, and hands the
// rest to the next job.
func walkFolder(inst *instance.Instance, m *folderMove, tell func(*vfs.FileDoc) error) error {
	var mimes []interface{}
	for _, mime := range pointerMimes() {
		mimes = append(mimes, mime)
	}
	if len(mimes) == 0 {
		return nil
	}
	// A folder of the cursor renamed or moved since the last page is read to
	// its end: tell checks each pointer where it is now.
	reading := m.Reading
	if len(reading) == 0 {
		reading = []readCursor{{DirID: m.DirID}}
	}
	// Each folder and each pointer read counts against the page.
	for budget := lookupPageSize; budget > 0 && len(reading) > 0; {
		top := &reading[len(reading)-1]
		var children []*vfs.DirOrFileDoc
		req := &couchdb.FindRequest{
			UseIndex: "dir-children",
			Selector: mango.And(
				mango.Equal("dir_id", top.DirID),
				mango.Gt("_id", top.After),
				mango.Or(mango.Equal("type", consts.DirType), mango.In("mime", mimes)),
			),
			Sort:  mango.SortBy{{Field: "dir_id", Direction: mango.Asc}, {Field: "_id", Direction: mango.Asc}},
			Limit: budget,
		}
		if err := findDocs(inst, consts.Files, req, &children); err != nil {
			return err
		}
		if len(children) == 0 {
			reading = reading[:len(reading)-1]
			continue
		}
		for _, child := range children {
			budget--
			top.After = child.ID()
			sub, file := child.Refine()
			if sub != nil {
				reading = append(reading, readCursor{DirID: sub.ID()})
				break
			}
			if err := tell(file); err != nil {
				return err
			}
		}
	}
	if len(reading) == 0 {
		return nil
	}
	rest := *m
	rest.Reading = reading
	return pushFolderMove(inst, &rest)
}

// toldWithFolder tells if a file of the tree is a pointer that holds the
// identity of its document, out of the trash, in the drive the folder is in
// now. The root of a single-file drive takes its drive with it, as when it
// moves alone.
func toldWithFolder(r *ScopeResolver, to string, file *vfs.FileDoc) (bool, error) {
	if file.Trashed || file.Pointer == nil || !matchesTrustedDocument(file, file.Mime, file.Pointer.ExternalID) ||
		r.roots.IsFileDriveRoot(file.ID()) {
		return false, nil
	}
	drive, err := r.roots.ClosestDriveIDContaining(file.DirID)
	if inNoKnownPlace(err) {
		return false, nil
	}
	return err == nil && drive == to, err
}

// pushFolderEvent pushes the event of a pointer whose folder changed drive:
// it left the folder it is in, from the drive the folder was in.
func pushFolderEvent(inst *instance.Instance, m *folderMove, file *vfs.FileDoc, to, driveName string) error {
	item := capture.FileItem(file)
	id := uuid.NewV5(folderEventNamespace, m.Gesture+"\x00"+file.ID()).String()
	return pushDecidedMove(inst, capture.Event{Action: capture.Moved, Item: item, Before: &item, Origin: m.Origin, Time: m.At},
		id, m.FromDrive, to, driveName)
}

var folderEventNamespace = uuid.Must(uuid.FromString("8d1c4a6e-2f3b-5e7a-9c0d-1e2f3a4b5c6d"))

// pushFolderTrash pushes the event of a pointer trashed or restored with its
// folder, dated by that gesture rather than by the last write of the file.
func pushFolderTrash(inst *instance.Instance, m *folderMove, file *vfs.FileDoc) error {
	item := capture.FileItem(file)
	item.UpdatedAt = m.At
	msg, err := newEventMessage(capture.Event{Action: m.Action, Item: item, Origin: m.Origin, Time: m.At})
	if err != nil {
		return err
	}
	msg.ID = uuid.NewV5(folderEventNamespace, m.Gesture+"\x00"+file.ID()).String()
	return pushEventJob(inst, msg)
}

func pushEventJob(inst *instance.Instance, msg *eventMessage) error {
	raw, err := job.NewMessage(msg)
	if err != nil {
		return err
	}
	_, err = job.System().PushJob(inst, &job.JobRequest{WorkerType: WorkerEvents, Message: raw})
	return err
}

// pushDecidedMove pushes the job of a moved event whose drives are already
// known, which the job publishes as is. An empty id keeps the drawn one.
func pushDecidedMove(inst *instance.Instance, e capture.Event, id, fromDrive, to, driveName string) error {
	// Dated as capture.Record dates a gesture: the side service dates its
	// answer with it.
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	msg, err := newEventMessage(e)
	if err != nil {
		return err
	}
	if id != "" {
		msg.ID = id
	}
	msg.Data.From.DriveID = fromDrive
	msg.Data.DriveID, msg.Data.DriveName = to, driveName
	msg.Decided = true
	return pushEventJob(inst, msg)
}

// EnteredDrive is DriveAbove with the name of the drive, read once for the
// pointers of a folder moved from another instance: the folders the move
// makes are no drives, so they all enter the drive of the destination.
func EnteredDrive(inst *instance.Instance, dirID string) (string, string, bool, error) {
	id, known, err := DriveAbove(inst, dirID)
	if err != nil || !known || id == "" {
		return id, "", known, err
	}
	s, err := sharing.FindSharing(inst, id)
	if err != nil {
		return "", "", false, err
	}
	return id, s.Description, true, nil
}

// TellMovedAcross pushes the event of a pointer of a folder moved from
// another instance of the stack, before arriving on inst after. The drive
// it left is read before the move, since the folders it left are destroyed
// before the job runs, and so is the drive it entered (EnteredDrive).
// Nothing is told when both are the same, or out of any drive.
func TellMovedAcross(inst *instance.Instance, from string, before, after *vfs.FileDoc, fromDrive, to, driveName string, origin capture.Origin) error {
	if !config.GetConfig().PointerCommands || !MovedToAnotherFolder(before, after, true) || to == fromDrive {
		return nil
	}
	item := capture.FileItem(before)
	item.Instance = from
	return pushDecidedMove(inst, capture.Event{Action: capture.Moved, Item: capture.FileItem(after), Before: &item, Origin: origin},
		"", fromDrive, to, driveName)
}

// pointerMimes are the mime types of the pointers the side services send
// commands for, sorted, as the stack stores them.
func pointerMimes() []string {
	var mimes []string
	for _, sender := range config.GetConfig().PointerSenders {
		for _, mime := range sender.Mimes {
			mime, _ = vfs.ExtractMimeAndClass(mime)
			if !slices.Contains(mimes, mime) {
				mimes = append(mimes, mime)
			}
		}
	}
	slices.Sort(mimes)
	return mimes
}
