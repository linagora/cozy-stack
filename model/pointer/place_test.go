package pointer

import (
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestPlacementUsesPathBoundaries(t *testing.T) {
	p := placer{drives: sharing.DriveRoots{"id": "/Team"}, shared: []string{"/Shared"}}
	for path, want := range map[string]place{"/Team": placeDrive, "/Team/x": placeDrive, "/Teams": placePersonal, "/Shared/x": placeShared} {
		if got := p.ofPath(path); got != want {
			t.Errorf("%s: %v", path, got)
		}
	}
}

func TestFreshInstanceHasPersonalScope(t *testing.T) {
	if testing.Short() {
		t.Skip("requires an instance")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	p, err := newPlacer(inst)
	require.NoError(t, err)
	ok, err := p.isIn(&vfs.FileDoc{DirID: "io.cozy.files.root-dir"}, placePersonal)
	require.NoError(t, err)
	require.True(t, ok)
}
