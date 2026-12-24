package pointer

import (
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

// writePending records the event to send for the creation of the file.
func writePending(inst *instance.Instance, fileID, app, proof, driveID string) error {
	doc := couchdb.JSONDoc{Type: consts.PointerSyncs, M: map[string]interface{}{
		"_id": pendingID(fileID), "app": app, "proof": proof, "drive_id": driveID,
	}}
	err := couchdb.CreateNamedDocWithDB(inst, &doc)
	if couchdb.IsConflictError(err) {
		// A delivery before wrote it: the same command, the same record.
		return nil
	}
	return err
}

// publishPending pushes the job of the event of the creation of the file, if
// it is still pending. It tells if a record was found.
func publishPending(inst *instance.Instance, fileID string) (bool, error) {
	var pending couchdb.JSONDoc
	err := couchdb.GetDoc(inst, consts.PointerSyncs, pendingID(fileID), &pending)
	if couchdb.IsNotFoundError(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	doc, err := inst.VFS().FileByID(fileID)
	if err != nil {
		return true, err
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
	raw, err := job.NewMessage(&eventMessage{ID: createdEventID(fileID), Type: rabbitmq.RoutingKeyDriveFileCreated, Data: data})
	if err != nil {
		return true, err
	}
	_, err = pushJob(inst, &job.JobRequest{WorkerType: WorkerEvents, Message: raw})
	return true, err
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
