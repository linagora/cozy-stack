package sharing

import (
	"context"
	"testing"

	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

func TestTheReplicatorRefusesADrive(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()

	drive := &Sharing{SID: "drive", Drive: true, Active: true, Owner: true}
	require.ErrorIs(t, drive.Replicate(inst, 0), ErrDriveNotReplicated)
	require.ErrorIs(t, drive.Upload(inst, context.Background(), 0), ErrDriveNotReplicated)
	require.ErrorIs(t, drive.HandleFileUpload(inst, "key", nil), ErrDriveNotReplicated)
}

func TestCreateRequestKeepsTheMode(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()

	request := func(id string, drive bool) *Sharing {
		return &Sharing{
			SID:         id,
			Drive:       drive,
			Rules:       []Rule{{Title: "dir", DocType: consts.Files, Values: []string{"dir"}}},
			Members:     []Member{{Status: MemberStatusOwner, Instance: "https://alice.example.net"}, {Status: MemberStatusReady}},
			Credentials: []Credentials{{State: "state"}},
		}
	}
	for id, drive := range map[string]bool{"was-a-drive": true, "was-synchronized": false} {
		require.NoError(t, request(id, drive).CreateRequest(inst))
		require.NoError(t, request(id, drive).CreateRequest(inst))
		require.ErrorIs(t, request(id, !drive).CreateRequest(inst), ErrInvalidSharing)
		s, err := FindSharing(inst, id)
		require.NoError(t, err)
		require.Equal(t, drive, s.Drive)
	}
}
