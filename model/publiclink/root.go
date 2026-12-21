package publiclink

import (
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/consts"
)

// RootID returns the file or folder shared by the link. It accepts only a
// single, explicit file target.
func RootID(p *permission.Permission) string {
	if p == nil || p.Type != permission.TypeShareByLink {
		return ""
	}
	var id string
	for _, rule := range p.Permissions {
		if rule.Type != consts.Files {
			continue
		}
		if (rule.Selector != "" && rule.Selector != "_id") || len(rule.Values) != 1 || id != "" {
			return ""
		}
		id = rule.Values[0]
	}
	return id
}
