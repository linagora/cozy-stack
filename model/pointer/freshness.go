package pointer

import (
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/vfs"
)

// changedSince tells if the file was made or changed, by a person or a client
// of the files API, at or after the time: the service's own writes leave
// cozyMetadata.updatedAt as it is.
func changedSince(f *vfs.FileDoc, at time.Time) bool {
	last := f.CreatedAt
	if f.CozyMetadata != nil && f.CozyMetadata.UpdatedAt.After(last) {
		last = f.CozyMetadata.UpdatedAt
	}
	return !last.Before(at)
}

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
