package driveevents

import (
	"os"
	"path"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/couchdb/mango"
	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/cozy/cozy-stack/pkg/prefixer"
)

// DriveRoots reads the root paths of the shared drives owned by the instance,
// by sharing id. Set by the sharing package.
var DriveRoots func(db prefixer.Prefixer) (map[string]string, error)

var externalIDIndex = mango.MakeIndex(consts.Files, "by-external-id", mango.IndexDef{Fields: []string{"metadata.externalId"}})

// driveAt returns the drive of the deepest root that holds the path, or "".
func driveAt(roots map[string]string, p string) string {
	var found string
	deepest := -1
	for sid, root := range roots {
		if strings.HasPrefix(p, root+"/") && len(root) > deepest {
			found, deepest = sid, len(root)
		}
	}
	return found
}

// DirMovedWorkerType is the type of the jobs that tell the pointers of a folder
// that changed drive, when this could not be done at the move.
const DirMovedWorkerType = "drive-dir-moved"

func registerDirWorker() {
	job.AddWorker(&job.WorkerConfig{
		WorkerType:   DirMovedWorkerType,
		Concurrency:  1,
		MaxExecCount: 10,
		RetryDelay:   5 * time.Second,
		Reserved:     true,
		Timeout:      time.Minute,
		WorkerFunc:   workDirMoved,
	})
}

type dirMoved struct {
	DirID   string `json:"dir_id"`
	OldPath string `json:"old_path"`
	NewPath string `json:"new_path"`
	// Who moved the folder: read nowhere else at the retry
	By     string      `json:"by,omitempty"`
	Author *vfs.Author `json:"author,omitempty"`
}

func dirChanged(db prefixer.Prefixer, olddoc, newdoc *vfs.DirDoc) {
	if !config.PointerPreview() {
		return
	}
	if DriveRoots == nil {
		return
	}
	err := emitDirMoved(db, olddoc.Fullpath, newdoc)
	if err == nil {
		return
	}
	// The move is done and cannot be undone: the job system gives the retries
	logger.WithDomain(db.DomainName()).WithNamespace("drive-events").
		Errorf("Cannot tell the pointers of %s now, it will be retried: %s", newdoc.DocID, err)
	sys := job.SystemUnsafe()
	if sys == nil || !config.GetConfig().RabbitMQ.Enabled {
		return
	}
	g := newdoc.Gesture()
	msg, err := job.NewMessage(dirMoved{DirID: newdoc.DocID, OldPath: olddoc.Fullpath, NewPath: newdoc.Fullpath, By: g.By, Author: g.Author})
	if err == nil {
		_, err = sys.PushJob(db, &job.JobRequest{WorkerType: DirMovedWorkerType, Message: msg})
	}
	if err != nil {
		logger.WithDomain(db.DomainName()).WithNamespace("drive-events").
			Errorf("Cannot retry the pointers of %s: %s", newdoc.DocID, err)
	}
}

// emitDirMoved tells the pointers below a folder that was at oldPath, and is
// now at the path of dir.
func emitDirMoved(db prefixer.Prefixer, oldPath string, dir *vfs.DirDoc) error {
	after, err := DriveRoots(db)
	if err != nil {
		return err
	}
	if len(after) == 0 {
		return nil
	}
	// The roots are read after the move: a drive rooted in the moved folder
	// was under its old path
	before := make(map[string]string, len(after))
	for sid, root := range after {
		switch {
		case root == dir.Fullpath:
			before[sid] = oldPath
		case strings.HasPrefix(root, dir.Fullpath+"/"):
			before[sid] = oldPath + root[len(dir.Fullpath):]
		default:
			before[sid] = root
		}
	}
	return EmitDriveChanges(db, dir, oldPath, before, after)
}

func workDirMoved(ctx *job.TaskContext) error {
	if !config.PointerPreview() {
		return nil
	}
	var msg dirMoved
	if err := ctx.UnmarshalMessage(&msg); err != nil {
		return err
	}
	dir, err := vfs.NewCouchdbIndexer(ctx.Instance).DirByID(msg.DirID)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	// Moved again since: that move told its own
	if dir.Fullpath != msg.NewPath || DriveRoots == nil {
		return nil
	}
	dir.MarkGesture(vfs.Gesture{By: msg.By, Author: msg.Author})
	return emitDirMoved(ctx.Instance, msg.OldPath, dir)
}

// EmitDriveChanges tells, with a file.moved per pointer, that the pointers
// below the folder are not in the same drive as before: the folder was at
// oldPath, and the roots of the drives were those of before. It writes
// cozyMetadata.updatedAt of each of these pointers, so that a sync read before
// does not take them for the copies of nobody. A failure before the write is
// returned, and nothing was told: the caller can do it again. The gesture is
// the one of the folder.
func EmitDriveChanges(db prefixer.Prefixer, dir *vfs.DirDoc, oldPath string, before, after map[string]string) error {
	if !config.PointerPreview() {
		return nil
	}
	if driveAt(before, oldPath+"/x") == driveAt(after, dir.Fullpath+"/x") {
		return nil
	}
	pointers, dirs, err := pointersBelow(db, dir)
	if err != nil {
		return err
	}
	type moved struct {
		file *vfs.FileDoc
		from string
		to   string
	}
	var changed []moved
	var olddocs, newdocs []interface{}
	now := time.Now()
	for _, f := range pointers {
		parent, ok := dirs[f.DirID]
		if !ok {
			continue
		}
		newPath := path.Join(parent, f.DocName)
		oldFilePath := oldPath + newPath[len(dir.Fullpath):]
		from, to := driveAt(before, oldFilePath), driveAt(after, newPath)
		if from == to {
			continue
		}
		updated := f.Clone().(*vfs.FileDoc)
		if updated.CozyMetadata == nil {
			updated.CozyMetadata = vfs.NewCozyMetadata("")
		}
		updated.CozyMetadata.UpdatedAt = now
		changed = append(changed, moved{file: updated, from: from, to: to})
		olddocs = append(olddocs, f)
		newdocs = append(newdocs, updated)
	}
	if len(changed) == 0 {
		return nil
	}
	if err := couchdb.BulkUpdateDocs(db, consts.Files, newdocs, olddocs); err != nil {
		return err
	}
	names := map[string]string{}
	lists := map[string]driveList{}
	for _, m := range changed {
		ref := &vfs.FileRef{ID: m.file.ID(), Instance: db.DomainName(), DirID: m.file.DirID, DriveID: m.from}
		data := fileDataIn(db, m.file, ref, m.to, "")
		data.told(dir.Gesture())
		if _, ok := names[m.to]; !ok {
			names[m.to] = driveName(db.DomainName(), m.to)
		}
		data.DriveName = names[m.to]
		withArrivalMembers(data, lists)
		emit(db, FileMoved, data)
	}
	return nil
}

// pointersBelow returns the pointers of the folder and of its subfolders, and
// the paths of these folders by id.
func pointersBelow(db prefixer.Prefixer, dir *vfs.DirDoc) ([]*vfs.FileDoc, map[string]string, error) {
	dirs := map[string]string{dir.DocID: dir.Fullpath}
	const limit = 1000
	start, stop := dir.Fullpath+"/", dir.Fullpath+"/￰"
	for i := 0; i < 128; i++ {
		var children []*vfs.DirDoc
		req := &couchdb.FindRequest{
			UseIndex: "dir-by-path",
			Selector: mango.And(mango.Gt("path", start), mango.Lt("path", stop)),
			Limit:    limit,
		}
		if err := couchdb.FindDocs(db, consts.Files, req, &children); err != nil {
			return nil, nil, err
		}
		for _, child := range children {
			if child.Type == consts.DirType && strings.HasPrefix(child.Fullpath, dir.Fullpath+"/") {
				dirs[child.DocID] = child.Fullpath
			}
		}
		if len(children) < limit {
			break
		}
		start = children[len(children)-1].Fullpath
	}

	if err := couchdb.DefineIndex(db, externalIDIndex); err != nil {
		return nil, nil, err
	}
	var files []*vfs.FileDoc
	req := &couchdb.FindRequest{UseIndex: "by-external-id", Selector: mango.And(mango.Equal("type", consts.FileType), mango.Exists("metadata.externalId")), Limit: 10000}
	if err := couchdb.FindDocs(db, consts.Files, req, &files); err != nil {
		return nil, nil, err
	}
	var below []*vfs.FileDoc
	for _, f := range files {
		if _, ok := dirs[f.DirID]; ok && IsPointer(f) && !f.Trashed {
			below = append(below, f)
		}
	}
	return below, dirs, nil
}
