package files

import (
	"net/http"
	"strings"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/jsonapi"
)

const (
	ActionDownload = "download"
	ActionShare    = "share"
	ActionPreview  = "preview"
	ActionDelete   = "delete"
)

// CheckAntivirusAction checks if the requested action is allowed based on the file's
// antivirus scan status and the instance's antivirus configuration.
// Returns nil if allowed, or a jsonapi.Error with status 451 if blocked.
func CheckAntivirusAction(inst *instance.Instance, file *vfs.FileDoc, action string) error {
	if file == nil {
		return nil
	}
	avConfig := config.GetAntivirusConfig(inst.ContextName)
	if avConfig == nil || !avConfig.Enabled {
		return nil
	}
	status := getFileAntivirusStatus(file)
	if isActionAllowed(avConfig, status, action) {
		return nil
	}
	return newAntivirusBlockedError(file, action, status)
}

// allowArchiveDownload returns a filter for vfs.Archive.Serve that leaves out
// of a zip archive the files that the antivirus policy forbids to download,
// including the ones found inside the archived directories.
func allowArchiveDownload(inst *instance.Instance) func(*vfs.FileDoc) bool {
	return func(file *vfs.FileDoc) bool {
		return CheckAntivirusAction(inst, file, ActionDownload) == nil
	}
}

// fileWithVersionScan returns a copy of file with the antivirus status of an
// old version, as the policy applies to the bytes that are served. A version
// saved before versions had a status keeps the check on the current content.
func fileWithVersionScan(file *vfs.FileDoc, version *vfs.Version) *vfs.FileDoc {
	if version.AntivirusScan == nil {
		return file
	}
	withScan := *file
	withScan.AntivirusScan = version.AntivirusScan
	return &withScan
}

// FilterAntivirusBlockedDocs hides from a changes feed the files that the
// antivirus configuration forbids to download, so that sync clients do not
// try to fetch content that would be refused with a 451.
//
// A blocked file is dropped when the client could not have downloaded its
// blocked content, or when its scan failed, so that it keeps its previous
// version. Otherwise it is replaced by a tombstone, so that the client removes
// a content it may have downloaded while the scan was running. A blocked file
// moved to the trash is kept as is: only the download is forbidden, and
// trashing a file triggers none on the clients.
//
// clientID is the OAuth client that reads the feed. A change that would be
// dropped is kept for the client that uploaded the content: it already has
// this content and downloads nothing, but it needs the last revision of the
// file, or its next write would be refused for a stale If-Match.
func FilterAntivirusBlockedDocs(inst *instance.Instance, clientID string, changes *couchdb.ChangesResponse) {
	avConfig := config.GetAntivirusConfig(inst.ContextName)
	if avConfig == nil || !avConfig.Enabled || len(changes.Results) == 0 {
		return
	}

	pendingBlocked := !isActionAllowed(avConfig, vfs.AVStatusPending, ActionDownload)
	results := make([]couchdb.Change, 0, len(changes.Results))
	for _, change := range changes.Results {
		if change.Doc.M["type"] != consts.FileType {
			results = append(results, change)
			continue
		}
		status := getChangeAntivirusStatus(change.Doc)
		if isActionAllowed(avConfig, status, ActionDownload) {
			results = append(results, change)
			continue
		}
		trashed, _ := change.Doc.M["trashed"].(bool)
		switch decideBlockedChange(status, trashed, pendingBlocked) {
		case keepBlockedChange:
			results = append(results, change)
		case tombstoneBlockedChange:
			results = append(results, makeAntivirusBlockedChange(change))
		case dropBlockedChange:
			if clientID != "" && getChangeUploaderClientID(change.Doc) == clientID {
				results = append(results, change)
			}
		}
	}
	changes.Results = results
}

// filterAntivirusBlockedFiles leaves out of a listing the files that the
// antivirus configuration forbids to download, so that sync clients do not try
// to fetch them. A listing has no deletion to tell: no tombstone is needed. A
// file in the trash is kept, as in the changes feeds.
//
// clientID is the OAuth client that lists the files. As in the changes feeds, a
// blocked file is kept for the client that uploaded it: Desktop lists with this
// route a folder it re-includes in its sync, whose files may still be on the
// disk, and a file missing from the listing would be uploaded again as a
// conflicting copy. A copy downloaded by another client is not covered.
func filterAntivirusBlockedFiles(inst *instance.Instance, clientID string, results []vfs.DirOrFileDoc) []vfs.DirOrFileDoc {
	avConfig := config.GetAntivirusConfig(inst.ContextName)
	if avConfig == nil || !avConfig.Enabled {
		return results
	}

	kept := make([]vfs.DirOrFileDoc, 0, len(results))
	for _, dof := range results {
		_, file := dof.Refine()
		if file != nil && !file.Trashed &&
			!isActionAllowed(avConfig, getFileAntivirusStatus(file), ActionDownload) &&
			(clientID == "" || getFileUploaderClientID(file) != clientID) {
			continue
		}
		kept = append(kept, dof)
	}
	return kept
}

// getFileUploaderClientID returns the id of the OAuth client that uploaded the
// content of a file, or "" if none did.
func getFileUploaderClientID(file *vfs.FileDoc) string {
	if file.CozyMetadata == nil || file.CozyMetadata.UploadedBy == nil {
		return ""
	}
	return file.CozyMetadata.UploadedBy.Client["id"]
}

// blockedChangeOutcome is what a changes feed shows of a blocked file.
type blockedChangeOutcome int

const (
	keepBlockedChange blockedChangeOutcome = iota
	dropBlockedChange
	tombstoneBlockedChange
)

// decideBlockedChange tells whether a blocked file is kept as is, dropped from
// a changes feed or replaced by a tombstone.
func decideBlockedChange(status string, trashed, pendingBlocked bool) blockedChangeOutcome {
	switch {
	case trashed:
		// Trashing a file triggers no download on the clients.
		return keepBlockedChange
	case status == vfs.AVStatusPending:
		// Every content change sets the file back to pending: a tombstone
		// would make the clients delete and download it again each time.
		return dropBlockedChange
	case status == vfs.AVStatusSkipped:
		// Skipped is written with the content: it was never downloadable.
		return dropBlockedChange
	case status == vfs.AVStatusError:
		// The scan failed, which tells nothing of the content, and nothing
		// scans it again: a tombstone would make the clients delete their
		// copy, even the one that uploaded the file.
		return dropBlockedChange
	case pendingBlocked:
		// The verdict follows a pending state, during which the clients
		// could not download the content.
		return dropBlockedChange
	default:
		// The clients may have downloaded the content during the scan.
		return tombstoneBlockedChange
	}
}

// makeAntivirusBlockedChange hides a file whose antivirus verdict forbids the
// download by telling the sync clients it was deleted.
func makeAntivirusBlockedChange(change couchdb.Change) couchdb.Change {
	var rev string
	if len(change.Changes) > 0 {
		rev = change.Changes[0].Rev
	}
	return *couchdb.MakeChangeForDeletion(change.DocID, rev, change.Seq)
}

// getChangeAntivirusStatus returns the antivirus status of a file document
// from a changes feed, with the same "clean" default as getFileAntivirusStatus.
func getChangeAntivirusStatus(doc couchdb.JSONDoc) string {
	scan, _ := doc.M["antivirus_scan"].(map[string]interface{})
	status, _ := scan["status"].(string)
	if status == "" {
		return vfs.AVStatusClean
	}
	return status
}

// getChangeUploaderClientID returns the id of the OAuth client that uploaded
// the content of a file document from a changes feed, or "" if none did.
func getChangeUploaderClientID(doc couchdb.JSONDoc) string {
	meta, _ := doc.M["cozyMetadata"].(map[string]interface{})
	uploadedBy, _ := meta["uploadedBy"].(map[string]interface{})
	client, _ := uploadedBy["oauthClient"].(map[string]interface{})
	id, _ := client["id"].(string)
	return id
}

// getFileAntivirusStatus returns the antivirus status of a file.
// If the file has no AntivirusScan data, it returns "clean" as the default status.
func getFileAntivirusStatus(file *vfs.FileDoc) string {
	if file == nil {
		return vfs.AVStatusClean
	}
	if file.AntivirusScan == nil {
		return vfs.AVStatusClean
	}
	if file.AntivirusScan.Status == "" {
		return vfs.AVStatusClean
	}
	return file.AntivirusScan.Status
}

// isActionAllowed checks if the given action is in the list of allowed actions
// for the given antivirus status.
func isActionAllowed(cfg *config.AntivirusContextConfig, status, action string) bool {
	if cfg == nil || cfg.Actions == nil {
		return true
	}

	allowedActions, ok := cfg.Actions[status]
	if !ok {
		// Status not configured - default to allow for safety
		return true
	}

	for _, allowed := range allowedActions {
		if strings.EqualFold(allowed, action) {
			return true
		}
	}
	return false
}

// newAntivirusBlockedError creates a jsonapi.Error with status 451
// (Unavailable For Legal Reasons) for blocked antivirus actions.
func newAntivirusBlockedError(file *vfs.FileDoc, action, status string) *jsonapi.Error {
	detail := "Action '" + action + "' is blocked for files with antivirus status '" + status + "'"
	if status == vfs.AVStatusInfected && file != nil && file.AntivirusScan != nil && file.AntivirusScan.VirusName != "" {
		detail += " (detected: " + file.AntivirusScan.VirusName + ")"
	}

	return &jsonapi.Error{
		Status: http.StatusUnavailableForLegalReasons, // 451
		Title:  "Unavailable For Legal Reasons",
		Code:   "antivirus_blocked",
		Detail: detail,
	}
}
