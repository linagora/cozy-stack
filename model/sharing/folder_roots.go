package sharing

import (
	"encoding/json"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

// ClassicSharingRoots returns the paths of the folders and the ids of the
// single files at the root of an active sharing that the instance receives and
// that is not a drive: the files below the folders, and the shared files, are
// replicas of the files of the owner. The originals of the owner are its own.
func ClassicSharingRoots(inst *instance.Instance) ([]string, map[string]bool, error) {
	req := &couchdb.ViewRequest{
		StartKey:    []string{consts.Sharings},
		EndKey:      []string{consts.Sharings, couchdb.MaxString},
		IncludeDocs: true,
	}
	var res couchdb.ViewResponse
	if err := couchdb.ExecView(inst, couchdb.FilesReferencedByView, req, &res); err != nil {
		return nil, nil, err
	}
	pathsBySharing := map[string][]string{}
	filesBySharing := map[string][]string{}
	var ids []string
	for _, row := range res.Rows {
		var doc sharedRootDoc
		if err := json.Unmarshal(row.Doc, &doc); err != nil {
			return nil, nil, err
		}
		for _, ref := range doc.ReferencedBy {
			if ref.Type != consts.Sharings {
				continue
			}
			_, seenDir := pathsBySharing[ref.ID]
			_, seenFile := filesBySharing[ref.ID]
			if !seenDir && !seenFile {
				ids = append(ids, ref.ID)
			}
			if doc.Type == consts.DirType {
				pathsBySharing[ref.ID] = append(pathsBySharing[ref.ID], doc.Path)
			} else {
				filesBySharing[ref.ID] = append(filesBySharing[ref.ID], doc.ID)
			}
		}
	}
	if len(ids) == 0 {
		return nil, nil, nil
	}
	sharings, err := FindSharings(inst, ids)
	if err != nil {
		return nil, nil, err
	}
	var roots []string
	files := map[string]bool{}
	for _, s := range sharings {
		if s == nil || !s.Active || s.Drive || s.Owner {
			continue
		}
		roots = append(roots, pathsBySharing[s.SID]...)
		for _, id := range filesBySharing[s.SID] {
			files[id] = true
		}
	}
	return roots, files, nil
}
