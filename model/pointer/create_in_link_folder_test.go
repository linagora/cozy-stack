package pointer

import (
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/stretchr/testify/require"
)

// publicLink gives a public link on the folder, as Drive makes one.
func publicLink(t *testing.T, inst *instance.Instance, dirID string) {
	t.Helper()
	code, err := inst.MakeJWT(consts.ShareAudience, "link", consts.Files, "", time.Now())
	require.NoError(t, err)
	rules := permission.Set{{Type: consts.Files, Verbs: permission.Verbs(permission.GET), Values: []string{dirID}}}
	_, err = permission.CreateShareSet(inst, &permission.Permission{Type: permission.TypeWebapp, Permissions: rules},
		consts.Apps+"/drive", map[string]string{"link": code}, nil, permission.Permission{Permissions: rules}, nil, false)
	require.NoError(t, err)
}

// A folder with a public link, and the folders under it, keep the creation,
// and the ensure and the sync that follow leave it there.
func TestACreationInAFolderWithALinkStaysThere(t *testing.T) {
	inst := pointerInstance(t)
	shared, err := vfs.Mkdir(inst.VFS(), "/Shared", nil)
	require.NoError(t, err)
	sub, err := vfs.Mkdir(inst.VFS(), "/Shared/Sub", nil)
	require.NoError(t, err)
	publicLink(t, inst, shared.ID())

	require.NoError(t, deliver(batchOf(creationOf(inst, "doc", shared.ID()), creationOf(inst, "sub-doc", sub.ID()))))
	require.Equal(t, "/Shared/Plan.docs-note", pathOf(t, inst, livePointer(t, inst, "doc")))
	require.Equal(t, "/Shared/Sub/Plan.docs-note", pathOf(t, inst, livePointer(t, inst, "sub-doc")))

	require.NoError(t, deliver(batchOf(ensureOf(inst, "doc", "Plan.docs-note", "owner"))))
	require.NoError(t, deliver(batchOf(syncOf(inst, time.Date(2026, 12, 23, 11, 0, 0, 0, time.UTC),
		Wanted{DocExternalID: "doc", Name: "Plan.docs-note", Role: "owner"},
		Wanted{DocExternalID: "sub-doc", Name: "Plan.docs-note", Role: "owner"}))))
	require.Equal(t, "/Shared/Plan.docs-note", pathOf(t, inst, livePointer(t, inst, "doc")))
	require.Equal(t, "/Shared/Sub/Plan.docs-note", pathOf(t, inst, livePointer(t, inst, "sub-doc")))
}

// A folder with a public link that a sharing shares too is not used.
func TestACreationInAFolderWithALinkAndASharingGoesToTheAppFolder(t *testing.T) {
	inst := pointerInstance(t)
	shared, err := vfs.Mkdir(inst.VFS(), "/Shared", nil)
	require.NoError(t, err)
	publicLink(t, inst, shared.ID())
	require.NoError(t, couchdb.CreateDoc(inst, &sharing.Sharing{Owner: true, Active: true, Description: "Shared",
		Rules: []sharing.Rule{{Title: "Shared", DocType: consts.Files, Values: []string{shared.ID()}}}}))

	require.NoError(t, deliver(batchOf(creationOf(inst, "doc", shared.ID()))))
	require.Equal(t, "/Docs/Plan.docs-note", pathOf(t, inst, livePointer(t, inst, "doc")))
}
