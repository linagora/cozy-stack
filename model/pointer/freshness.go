package pointer

import (
	"path"
	"regexp"
	"strings"

	"github.com/cozy/cozy-stack/model/vfs"
)

// takenSuffix is a suffix uniqueName writes, " (2)" to " (maxSuffix)": any
// other number is in the name a person gave.
var takenSuffix = regexp.MustCompile(` \(([2-9]|[1-9][0-9])\)$`)

// unchanged tells if an ensure of w would change nothing in the pointer: the
// same role, the same place in or out of the trash, and the same name but for
// the suffix the stack takes in a folder where the name is taken, "A (2)".
func unchanged(f *vfs.FileDoc, w Wanted) bool {
	role, _ := f.Metadata[ExternalRoleKey].(string)
	if role != w.Role || (w.Trashed != nil && *w.Trashed != f.Trashed) {
		return false
	}
	if f.Trashed || f.DocName == w.Name {
		return true
	}
	ext := path.Ext(w.Name)
	if path.Ext(f.DocName) != ext {
		return false
	}
	return takenSuffix.ReplaceAllString(strings.TrimSuffix(f.DocName, ext), "") == strings.TrimSuffix(w.Name, ext)
}
