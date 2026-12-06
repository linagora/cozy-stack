package driveevents

import (
	"testing"

	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/stretchr/testify/assert"
)

// The event of a link names the files it shares and the rights it gives on
// them, and nothing of its other rules
func TestALinkEventNamesOnlyTheSharedFilesAndTheirVerbs(t *testing.T) {
	var got []*Link
	emit = func(_ prefixer.Prefixer, _ string, data any) { got = append(got, data.(*Link)) }
	t.Cleanup(func() { emit = Emit })
	db := prefixer.NewPrefixer(0, "alice.example", "alice")
	p := &permission.Permission{PID: "perm-1", Type: permission.TypeShareByLink, Permissions: permission.Set{
		{Type: consts.Files, Verbs: permission.Verbs(permission.GET), Values: []string{"f1", ""}},
		{Type: consts.Files, Verbs: permission.Verbs(permission.DELETE), Selector: "referenced_by", Values: []string{"f1"}},
		{Type: consts.Contacts, Verbs: permission.Verbs(permission.PUT), Values: []string{"c1"}},
	}}
	linkChanged(db, permission.LinkCreated, p)
	if assert.Len(t, got, 1) {
		assert.Equal(t, []string{"f1"}, got[0].FileIDs)
		assert.ElementsMatch(t, []string{"GET"}, got[0].Verbs)
	}
	got = nil
	empty := &permission.Permission{PID: "perm-2", Type: permission.TypeShareByLink, Permissions: permission.Set{
		{Type: consts.Files, Verbs: permission.Verbs(permission.GET), Values: []string{""}},
	}}
	linkChanged(db, permission.LinkCreated, empty)
	assert.Empty(t, got)
}
