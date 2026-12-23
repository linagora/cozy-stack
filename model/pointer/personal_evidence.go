package pointer

import (
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

var errIncompleteEvidence = errors.New("incomplete personal pointer evidence")

// inspectPersonalDocument observes one prevalidated personal root target. The
// sequence checks detect changes during collection, not after it or across a write.
func inspectPersonalDocument(inst *instance.Instance, mime, externalID string) (personalDocumentState, string, error) {
	files, err := collectPersonalFiles(inst, externalID)
	return classifyPersonalDocument(mime, externalID, personalEvidence{files: files, complete: err == nil, err: err})
}

func collectPersonalFiles(inst *instance.Instance, externalID string) ([]personalObservation, error) {
	before, err := couchdb.DBStatus(inst, consts.Files)
	if err != nil {
		return nil, err
	}
	shared, err := couchdb.DBStatus(inst, consts.Sharings)
	if err != nil {
		return nil, err
	}
	// Matching status reads do not exclude an intermediate read from a
	// lagging replica. Unknown replication factors are not evidence either.
	if !before.SingleReplica || !shared.SingleReplica || before.UpdateSeq == "" || shared.UpdateSeq == "" {
		return nil, errIncompleteEvidence
	}
	resolver, err := NewScopeResolver(inst)
	if err != nil {
		return nil, err
	}
	var observations []personalObservation
	// Include design rows in the count and cursor, but not in Files evidence.
	// Repeat the boundary row: skip=1 could lose its successor after deletion.
	var cursor string
	seen := 0
	for {
		page, err := readPersonalPage(inst, consts.Files, cursor)
		if err != nil {
			return nil, err
		}
		if page.TotalRows != before.DocCount || page.Rows == nil {
			return nil, errIncompleteEvidence
		}
		rows := page.Rows
		if cursor != "" {
			if len(rows) == 0 || rows[0].ID != cursor {
				return nil, errIncompleteEvidence
			}
			rows = rows[1:]
		}
		for _, row := range rows {
			if row.ID <= cursor {
				return nil, errIncompleteEvidence
			}
			cursor = row.ID
			if strings.HasPrefix(row.ID, "_design/") {
				continue
			}
			var file vfs.FileDoc
			if err := json.Unmarshal(row.Doc, &file); err != nil {
				return nil, err
			}
			if file.ID() != row.ID || file.Rev() == "" {
				return nil, errIncompleteEvidence
			}
			if !needsPersonalScope(&file, externalID) {
				continue
			}
			scope, ok, err := resolver.FileScope(&file)
			if err != nil {
				return nil, err
			}
			if !ok {
				scope = ""
			}
			observations = append(observations, personalObservation{&file, scope})
		}
		seen += len(rows)
		if seen == before.DocCount {
			break
		}
		if seen > before.DocCount || len(rows) == 0 {
			return nil, errIncompleteEvidence
		}
	}
	for doctype, seq := range map[string]string{consts.Files: before.UpdateSeq, consts.Sharings: shared.UpdateSeq} {
		after, err := couchdb.DBStatus(inst, doctype)
		if err != nil {
			return nil, err
		}
		if !after.SingleReplica || after.UpdateSeq != seq {
			return nil, errIncompleteEvidence
		}
	}
	return observations, nil
}

func readPersonalPage(inst *instance.Instance, doctype, cursor string) (couchdb.AllDocsResponse, error) {
	page := couchdb.AllDocsResponse{TotalRows: -1}
	body, err := couchdb.MakeAllDocsRequest(inst, doctype, &couchdb.AllDocsRequest{StartKey: cursor, Limit: 100})
	if err != nil {
		return page, err
	}
	defer body.Close()
	data, err := io.ReadAll(body)
	if err != nil {
		return page, err
	}
	err = json.Unmarshal(data, &page)
	return page, err
}

// A copy can still carry its source identity. A rename can change the MIME.
func needsPersonalScope(file *vfs.FileDoc, externalID string) bool {
	if p := file.Pointer; p != nil {
		return p.CopyOf != "" || p.ExternalID == "" || p.ExternalID == externalID
	}
	_, copyPending := file.Metadata["externalCopyOf"]
	return copyPending || file.Metadata["externalId"] == externalID
}
