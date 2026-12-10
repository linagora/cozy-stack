package sharing

import (
	"context"
	"testing"

	"github.com/cozy/cozy-stack/client/auth"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

// Fake workers, to see the jobs that the sharing code pushes: importing
// worker/share would run the real ones (see personal_contacts_test.go).
func init() {
	for _, worker := range []string{"share-replicate", "share-upload"} {
		job.AddWorker(&job.WorkerConfig{
			WorkerType:  worker,
			Concurrency: 1,
			WorkerFunc:  func(*job.TaskContext) error { return nil },
		})
	}
}

func TestTheReplicatorRefusesADrive(t *testing.T) {
	// The refusal comes before any use of the instance
	drive := &Sharing{SID: "drive", Drive: true, Active: true, Owner: true}
	require.ErrorIs(t, drive.Replicate(nil, 0), ErrDriveNotReplicated)
	require.ErrorIs(t, drive.InitialReplication(nil, nil), ErrDriveNotReplicated)
	require.ErrorIs(t, drive.Upload(nil, context.Background(), 0), ErrDriveNotReplicated)
	require.ErrorIs(t, drive.InitialUpload(nil, nil), ErrDriveNotReplicated)
	require.ErrorIs(t, drive.HandleFileUpload(nil, "key", nil), ErrDriveNotReplicated)
}

func TestDowngradeToReadOnlyDoesNotReplicateADrive(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()

	creds := Credentials{Client: &auth.Client{ClientID: "client-id"}, AccessToken: &auth.AccessToken{AccessToken: "token"}}
	drive := &Sharing{
		Drive:       true,
		Active:      true,
		Rules:       []Rule{{Title: "dir", DocType: consts.Files, Values: []string{"dir"}}},
		Members:     []Member{{Status: MemberStatusOwner, Instance: "https://alice.example.net"}, {Status: MemberStatusReady, Instance: "https://bob.example.net"}},
		Credentials: []Credentials{creds},
	}
	require.NoError(t, couchdb.CreateDoc(inst, drive))
	require.NoError(t, drive.DowngradeToReadOnly(inst, &APICredentials{Credentials: &creds}))
	require.True(t, drive.Members[1].ReadOnly)

	jobs, err := job.GetAllJobs(inst)
	require.NoError(t, err)
	for _, j := range jobs {
		require.NotContains(t, []string{"share-replicate", "share-upload"}, j.WorkerType)
	}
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

func TestCheckModeFields(t *testing.T) {
	require.Empty(t, (&Sharing{Triggers: Triggers{TrackIDs: []string{"t"}, ReplicateID: "r"}}).checkModeFields())
	require.Empty(t, (&Sharing{
		Drive: true, DriveRootType: DriveRootTypeDirectory, OrgDrive: true,
		Credentials: []Credentials{{DriveToken: "token"}},
	}).checkModeFields())

	checks := (&Sharing{SID: "drive", Drive: true, Triggers: Triggers{UploadID: "u"}}).checkModeFields()
	require.Len(t, checks, 1)
	require.Equal(t, "fields_of_other_mode", checks[0]["type"])
	require.Equal(t, []string{"triggers"}, checks[0]["fields"])
	// The field of the documents from before the multiple track triggers
	require.Len(t, (&Sharing{Drive: true, Triggers: Triggers{TrackID: "t"}}).checkModeFields(), 1)

	checks = (&Sharing{
		DriveRootType: DriveRootTypeFile, OrgDrive: true,
		Credentials: []Credentials{{}, {DriveToken: "token"}},
	}).checkModeFields()
	require.Len(t, checks, 1)
	require.Equal(t, []string{"drive_root_type", "org_drive", "drive_token"}, checks[0]["fields"])
}

func TestADriveHasNoRecipientSetup(t *testing.T) {
	// A nil instance: the setup of a synchronized share would panic on it
	drive := &Sharing{Drive: true, Rules: []Rule{{Title: "dir", DocType: consts.Files, Values: []string{"dir"}}}}
	require.NoError(t, drive.SetupReceiver(nil))
	require.Equal(t, Triggers{}, drive.Triggers)
}
