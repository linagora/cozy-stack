package driveevents

import (
	"github.com/cozy/cozy-stack/pkg/config/config"

	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/prefixer"
)

func linkChanged(db prefixer.Prefixer, change string, p *permission.Permission) {
	if !config.PointerPreview() {
		return
	}
	// File IDs and verbs are independent unions, not per-file grants. A consumer
	// making an access decision must read the authoritative permission rules.
	var ids, verbs []string
	seen := map[permission.Verb]bool{}
	for _, rule := range p.Permissions {
		if rule.Type != consts.Files || rule.Selector != "" {
			continue
		}
		for _, id := range rule.Values {
			if id != "" {
				ids = append(ids, id)
			}
		}
		for v := range rule.Verbs {
			if !seen[v] {
				seen[v] = true
				verbs = append(verbs, string(v))
			}
		}
	}
	if len(ids) == 0 {
		return
	}
	types := map[string]string{permission.LinkCreated: LinkCreated, permission.LinkUpdated: LinkUpdated, permission.LinkRevoked: LinkRevoked}
	emit(db, types[change], &Link{PermissionID: p.ID(), Instance: db.DomainName(), FileIDs: ids, Verbs: verbs})
}
