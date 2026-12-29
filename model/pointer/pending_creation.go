package pointer

import (
	"errors"
	"os"
	"runtime"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/gofrs/uuid/v5"
)

// A creation asked from Drive leaves a pending record, in the doctype only
// the stack reads, before it writes the pointer: the event of the creation is
// published again at each delivery of the command until it is sent, under one
// ID the side service can recognize. The record holds the proof; the file
// does not.
func pendingID(fileID string) string { return "created:" + fileID }

// createdEventID is the stable ID of the event of the creation of the file.
func createdEventID(fileID string) string {
	return uuid.NewV5(pointerNamespace, "created\x00"+fileID).String()
}

// writePending records the event to send for the creation of the file, on
// the instance of the file, and where the creation went, on the instance the
// command names: a later delivery finds the file there whatever the drives
// and the rights are by then.
func writePending(cmd, inst *instance.Instance, mime, docExternalID, fileID, app, proof, driveID string) error {
	if err := recordWhere(cmd, mime, docExternalID, inst.Domain, fileID); err != nil {
		return err
	}
	doc := couchdb.JSONDoc{Type: consts.PointerSyncs, M: map[string]interface{}{
		"_id": pendingID(fileID), "app": app, "proof": proof, "drive_id": driveID,
	}}
	if err := createOnce(inst, &doc); err != nil {
		return err
	}
	// Before the pointer: once the command is acked, the check publishes the
	// event if no job did.
	return scheduleCheck(inst, pendingCheck{FileID: fileID, Since: time.Now().UTC(), Delay: firstPendingCheck})
}

// WorkerPendingCreation checks a pending creation later, and publishes its
// event if it is still pending.
const WorkerPendingCreation = "pointer-pending"

// The checks of a pending creation: 10 min after the record, then twice as
// long each time, up to 4 h between two, for a day.
const (
	firstPendingCheck = 10 * time.Minute
	lastPendingCheck  = 4 * time.Hour
	pendingFor        = 24 * time.Hour
)

type pendingCheck struct {
	FileID string        `json:"file_id"`
	Since  time.Time     `json:"since"`
	Delay  time.Duration `json:"delay"`
}

func init() {
	job.AddWorker(&job.WorkerConfig{
		WorkerType:  WorkerPendingCreation,
		Concurrency: runtime.NumCPU(),
		// A second try, as a check that cannot schedule the next one ends
		// the chain.
		MaxExecCount: 2,
		Reserved:     true,
		Timeout:      time.Minute,
		WorkerFunc:   checkPending,
	})
}

// scheduleCheck stores the trigger of the check: it lasts across restarts.
func scheduleCheck(inst *instance.Instance, check pendingCheck) error {
	raw, err := job.NewMessage(&check)
	if err != nil {
		return err
	}
	t, err := job.NewTrigger(inst, job.TriggerInfos{Type: "@in", WorkerType: WorkerPendingCreation, Arguments: check.Delay.String()}, raw)
	if err != nil {
		return err
	}
	return job.System().AddTrigger(t)
}

// checkPending publishes the event of a creation still pending, drops a
// record whose file was never written, and checks again later while the
// event is not sent, for a day.
func checkPending(ctx *job.TaskContext) error {
	var check pendingCheck
	if err := ctx.UnmarshalMessage(&check); err != nil {
		return err
	}
	inst := ctx.Instance
	msg, found, err := pendingEvent(inst, check.FileID)
	if errors.Is(err, os.ErrNotExist) {
		return sentPending(inst, check.FileID)
	}
	if err == nil && !found {
		return nil
	}
	sent := false
	if err == nil {
		sent, err = publishEvent(ctx, ctx.Publisher, inst, msg)
	}
	if sent {
		return sentPending(inst, check.FileID)
	}
	next := min(2*check.Delay, lastPendingCheck)
	if time.Since(check.Since)+next > pendingFor {
		inst.Logger().WithNamespace("pointer").
			Errorf("The event of the creation of %s is still pending after a day: %v", check.FileID, err)
		return nil
	}
	check.Delay = next
	if err := scheduleCheck(inst, check); err != nil {
		inst.Logger().WithNamespace("pointer").
			Errorf("Cannot check the creation of %s again: %s", check.FileID, err)
		return err
	}
	return nil
}

// recordWhere records where the creation of the document goes. A record left
// by a delivery that stopped before its file is written is replaced: the
// caller found no file there, and the record must name the one it writes.
func recordWhere(cmd *instance.Instance, mime, docExternalID, domain, fileID string) error {
	return updateRecord(cmd, mime, docExternalID, map[string]interface{}{"instance": domain, "file_id": fileID})
}

// updateRecord sets fields of the record of the creation of the document,
// and keeps the others.
func updateRecord(cmd *instance.Instance, mime, docExternalID string, fields map[string]interface{}) error {
	marker := couchdb.JSONDoc{Type: consts.PointerSyncs, M: map[string]interface{}{}}
	err := couchdb.GetDoc(cmd, consts.PointerSyncs, creationID(mime, docExternalID), &marker)
	if err != nil && !couchdb.IsNotFoundError(err) {
		return err
	}
	same := true
	for k, v := range fields {
		same = same && marker.M[k] == v
	}
	if same {
		return nil
	}
	marker.Type = consts.PointerSyncs
	for k, v := range fields {
		marker.M[k] = v
	}
	if marker.Rev() != "" {
		return couchdb.UpdateDoc(cmd, &marker)
	}
	marker.M["_id"] = creationID(mime, docExternalID)
	return couchdb.CreateNamedDocWithDB(cmd, &marker)
}

// creationID names the trace of where the creation of a document went.
func creationID(mime, docExternalID string) string {
	return "creation:" + mime + ":" + docExternalID
}

// createOnce writes a record of the stack, unless a delivery before wrote it:
// the same command, the same record.
func createOnce(inst *instance.Instance, doc *couchdb.JSONDoc) error {
	err := couchdb.CreateNamedDocWithDB(inst, doc)
	if couchdb.IsConflictError(err) {
		return nil
	}
	return err
}

// createdWhere is the instance and the file of a creation of the document
// the command instance recorded, if any.
func createdWhere(cmd *instance.Instance, mime, docExternalID string) (string, string, error) {
	var marker couchdb.JSONDoc
	err := couchdb.GetDoc(cmd, consts.PointerSyncs, creationID(mime, docExternalID), &marker)
	if couchdb.IsNotFoundError(err) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	domain, _ := marker.M["instance"].(string)
	fileID, _ := marker.M["file_id"].(string)
	return domain, fileID, nil
}

// publishPending pushes the job of the event of the creation of the file, if
// it is still pending. It tells if a record was found.
func publishPending(inst *instance.Instance, fileID string) (bool, error) {
	msg, found, err := pendingEvent(inst, fileID)
	if err != nil || msg == nil {
		return found, err
	}
	raw, err := job.NewMessage(msg)
	if err != nil {
		return true, err
	}
	_, err = pushJob(inst, &job.JobRequest{WorkerType: WorkerEvents, Message: raw})
	return true, err
}

// pendingEvent is the event of the creation of the file, while it is
// pending: none without a record. It tells if a record was found.
func pendingEvent(inst *instance.Instance, fileID string) (*eventMessage, bool, error) {
	var pending couchdb.JSONDoc
	err := couchdb.GetDoc(inst, consts.PointerSyncs, pendingID(fileID), &pending)
	if couchdb.IsNotFoundError(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	doc, err := inst.VFS().FileByID(fileID)
	if err != nil {
		return nil, true, err
	}
	data := fileData{
		ID:        doc.ID(),
		DirID:     doc.DirID,
		Name:      doc.DocName,
		Mime:      doc.Mime,
		Metadata:  map[string]string{},
		UpdatedAt: doc.UpdatedAt.UTC(),
	}
	if doc.Pointer != nil {
		data.Metadata["externalId"] = doc.Pointer.ExternalID
		if doc.Pointer.Role != "" {
			data.Metadata["externalRole"] = doc.Pointer.Role
		}
	}
	data.WrittenBy, _ = pending.M["app"].(string)
	data.CreationProof, _ = pending.M["proof"].(string)
	if driveID, _ := pending.M["drive_id"].(string); driveID != "" {
		data.DriveID = driveID
		if s, err := sharing.FindSharing(inst, driveID); err == nil {
			data.DriveName = s.Description
		}
	}
	if data.UpdatedAt.IsZero() {
		data.UpdatedAt = time.Now().UTC()
	}
	return &eventMessage{ID: createdEventID(fileID), Type: rabbitmq.RoutingKeyDriveFileCreated, Data: data}, true, nil
}

// pushJob is replaced by the tests.
var pushJob = func(inst *instance.Instance, req *job.JobRequest) (*job.Job, error) {
	return job.System().PushJob(inst, req)
}

// sentPending drops the record of a creation whose event is sent.
func sentPending(inst *instance.Instance, fileID string) error {
	var pending couchdb.JSONDoc
	err := couchdb.GetDoc(inst, consts.PointerSyncs, pendingID(fileID), &pending)
	if couchdb.IsNotFoundError(err) {
		return nil
	}
	if err != nil {
		return err
	}
	pending.Type = consts.PointerSyncs
	if err := couchdb.DeleteDoc(inst, &pending); err != nil && !couchdb.IsNotFoundError(err) {
		return err
	}
	return nil
}
