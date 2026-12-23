package pointer

import (
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
)

type personalDocumentState uint8

const (
	personalDocumentAmbiguous personalDocumentState = iota
	personalDocumentAbsent
	personalDocumentExisting
)

type personalObservation struct {
	file  *vfs.FileDoc
	scope string // FileScope result; empty for ineligible or unresolved placement.
}

type personalEvidence struct {
	files    []personalObservation
	complete bool // Includes trash, pending copies and legacy entries, not just live hits.
	err      error
}

// classifyPersonalDocument is for a validated root ensure without a placement.
// Absence describes only this inventory. It grants neither a write nor a retry.
func classifyPersonalDocument(mime, externalID string, evidence personalEvidence) (personalDocumentState, string, error) {
	if evidence.err != nil || !evidence.complete || mime == "" || externalID == "" {
		return personalDocumentAmbiguous, "", evidence.err
	}
	var id string
	for _, row := range evidence.files {
		file := row.file
		if file == nil {
			return personalDocumentAmbiguous, "", nil
		}
		if row.scope == ScopeDrive && !file.Trashed && file.RestorePath == "" {
			continue
		}
		// A pending copy can still carry the source ID. A final server ID
		// supersedes ordinary metadata, including a stale copy marker.
		p := file.Pointer
		_, legacyCopy := file.Metadata["externalCopyOf"]
		if p == nil || p.ExternalID == "" {
			if legacyCopy || file.Metadata["externalId"] == externalID || p != nil {
				return personalDocumentAmbiguous, "", nil
			}
			continue
		}
		if p.CopyOf != "" {
			return personalDocumentAmbiguous, "", nil
		}
		if p.ExternalID != externalID {
			continue
		}
		// Renaming can change the MIME without removing the protected ID.
		if file.Mime != mime || file.Type != consts.FileType || file.ID() == "" || file.Trashed || file.RestorePath != "" {
			return personalDocumentAmbiguous, "", nil
		}
		if row.scope != ScopePersonal || id != "" {
			return personalDocumentAmbiguous, "", nil
		}
		id = file.ID()
	}
	if id == "" {
		return personalDocumentAbsent, "", nil
	}
	return personalDocumentExisting, id, nil
}
