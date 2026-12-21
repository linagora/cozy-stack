package sharing

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/crypto"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A fake worker, to see the jobs that the batch hands members over to.
func init() {
	job.AddWorker(&job.WorkerConfig{
		WorkerType:  "share-autoaccept",
		Concurrency: 1,
		WorkerFunc:  func(*job.TaskContext) error { return nil },
	})
}

// batchDrive returns a drive of a new owner, shared with new instances of the
// same stack that trust it, and with a member known by email only.
func batchDrive(t *testing.T, nbLocal int) (*instance.Instance, *Sharing, []*instance.Instance) {
	t.Helper()
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	suffix := fmt.Sprint(time.Now().UnixNano())
	newInstance := func(role string) *instance.Instance {
		name := role + suffix
		return testutils.NewSetup(t, name).GetTestInstance(&lifecycle.Options{
			Domain: name + ".batch.localhost", Email: name + "@cozy.tools",
		})
	}
	owner := newInstance("owner")
	cfg := config.GetConfig()
	contexts := cfg.Contexts
	cfg.Contexts = map[string]interface{}{config.DefaultInstanceContext: map[string]interface{}{
		"sharing": map[string]interface{}{
			"auto_accept_trusted": true,
			"trusted_domains":     []string{owner.Domain},
		},
	}}
	t.Cleanup(func() { cfg.Contexts = contexts })

	s := createDriveSharingForGroupTest(t, owner, "Batch "+suffix)
	s.Members[0].Instance = "https://" + owner.Domain
	member := func(email, url string) {
		s.Members = append(s.Members, Member{Status: MemberStatusMailNotSent, Email: email, Instance: url})
		s.Credentials = append(s.Credentials, Credentials{
			State:  string(crypto.Base64Encode(crypto.GenerateRandomBytes(StateLen))),
			XorKey: MakeXorKey(),
		})
	}
	var recipients []*instance.Instance
	for i := 0; i < nbLocal; i++ {
		r := newInstance(fmt.Sprintf("member%d-", i))
		recipients = append(recipients, r)
		member(fmt.Sprintf("member%d-%s@cozy.tools", i, suffix), "https://"+r.Domain)
	}
	member("external-"+suffix+"@cozy.tools", "")
	require.NoError(t, couchdb.UpdateDoc(owner, s))
	return owner, s, recipients
}

func runBatch(t *testing.T, owner *instance.Instance, s *Sharing) *Sharing {
	t.Helper()
	require.NoError(t, AcceptLocalMembers(context.Background(), owner, BatchAcceptMessage{SharingID: s.SID}))
	latest, err := FindSharing(owner, s.SID)
	require.NoError(t, err)
	return latest
}

func TestBatchAcceptsTheLocalMembers(t *testing.T) {
	owner, s, recipients := batchDrive(t, 2)
	external := len(s.Members) - 1

	require.NoError(t, s.SendInvitations(owner, nil))
	for i := range recipients {
		assert.True(t, s.Credentials[i].BatchPending)
		assert.Equal(t, MemberStatusMailNotSent, s.Members[i+1].Status)
	}
	assert.False(t, s.Credentials[external-1].BatchPending)
	assert.Equal(t, MemberStatusPendingInvitation, s.Members[external].Status)

	s = runBatch(t, owner, s)
	for i, r := range recipients {
		assert.Equal(t, MemberStatusReady, s.Members[i+1].Status)
		assert.False(t, s.Credentials[i].BatchPending)
		got, err := FindSharing(r, s.SID)
		require.NoError(t, err)
		assert.True(t, got.Active)
		assert.NotEmpty(t, got.ShortcutID)
		assert.NotEmpty(t, got.Credentials[0].DriveToken)
		// Each side holds the client that the other one issued
		assert.Equal(t, s.Credentials[i].Client.ClientID, got.Credentials[0].InboundClientID)
		assert.Equal(t, got.Credentials[0].Client.ClientID, s.Credentials[i].InboundClientID)
	}
	// The codes of the run are written in one write
	interact, err := permission.GetForShareInteract(owner, s.SID)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(interact.Rev(), "1-"), interact.Rev())
}

func TestBatchTakesOverAnAcceptedMember(t *testing.T) {
	owner, s, recipients := batchDrive(t, 1)
	require.NoError(t, s.SendInvitations(owner, nil))
	first := runBatch(t, owner, s)
	before, err := FindSharing(recipients[0], s.SID)
	require.NoError(t, err)

	// A run that stopped before it cleared the mark
	first.Credentials[0].BatchPending = true
	require.NoError(t, couchdb.UpdateDoc(owner, first))
	again := runBatch(t, owner, first)

	assert.False(t, again.Credentials[0].BatchPending)
	assert.Equal(t, first.Credentials[0].InboundClientID, again.Credentials[0].InboundClientID)
	assert.Equal(t, first.Credentials[0].Client.ClientID, again.Credentials[0].Client.ClientID)
	after, err := FindSharing(recipients[0], s.SID)
	require.NoError(t, err)
	assert.Equal(t, before.ShortcutID, after.ShortcutID)
	assert.Equal(t, before.Credentials[0].InboundClientID, after.Credentials[0].InboundClientID)
	assert.False(t, hasJob(t, recipients[0], "share-autoaccept"), "the pair needs nothing more")
}

func hasJob(t *testing.T, inst *instance.Instance, workerType string) bool {
	t.Helper()
	jobs, err := job.GetAllJobs(inst)
	require.NoError(t, err)
	for _, j := range jobs {
		if j.WorkerType == workerType {
			return true
		}
	}
	return false
}

func TestBatchHandsAMemberSavedOnTheOwnerToItsAutoAcceptJob(t *testing.T) {
	owner, s, recipients := batchDrive(t, 1)
	require.NoError(t, s.SendInvitations(owner, nil))
	// The owner's step of a run that stopped before the recipient's
	codes, err := s.createInteractCodes(owner, []int{1})
	require.NoError(t, err)
	r, err := s.invitation(owner, &s.Credentials[0], interactCodeOf(codes, &s.Members[1], 1))
	require.NoError(t, err)
	require.NoError(t, r.CreateRequest(recipients[0]))
	answer, err := r.prepareAnswer(recipients[0], s.Credentials[0].State)
	require.NoError(t, err)
	_, _, err = s.processAnswer(owner, answer)
	require.NoError(t, err)
	recipients[0].Blocked = true
	require.NoError(t, instance.Update(recipients[0]))

	s = runBatch(t, owner, s)
	assert.False(t, s.Credentials[0].BatchPending)
	assert.Equal(t, MemberStatusReady, s.Members[1].Status)
	assert.True(t, hasJob(t, recipients[0], "share-autoaccept"), "an auto-accept job on the recipient")
}

func TestBatchNeedsTheTrustOfTheRecipient(t *testing.T) {
	t.Run("NoMarkWithoutTrust", func(t *testing.T) {
		owner, s, _ := batchDrive(t, 1)
		config.GetConfig().Contexts = map[string]interface{}{}
		require.NoError(t, s.SendInvitations(owner, nil))
		assert.False(t, s.Credentials[0].BatchPending)
	})
	t.Run("TrustRemovedBeforeTheRun", func(t *testing.T) {
		owner, s, recipients := batchDrive(t, 1)
		require.NoError(t, s.SendInvitations(owner, nil))
		config.GetConfig().Contexts = map[string]interface{}{}

		s = runBatch(t, owner, s)
		assert.False(t, s.Credentials[0].BatchPending)
		assert.Equal(t, MemberStatusPendingInvitation, s.Members[1].Status)
		_, err := FindSharing(recipients[0], s.SID)
		assert.True(t, couchdb.IsNotFoundError(err), "no invitation on the recipient: %v", err)
	})
}

func TestStoppedBatchKeepsTheMarksAndARun(t *testing.T) {
	owner, s, _ := batchDrive(t, 1)
	require.NoError(t, s.SendInvitations(owner, nil))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.NoError(t, AcceptLocalMembers(ctx, owner, BatchAcceptMessage{SharingID: s.SID}))

	s, err := FindSharing(owner, s.SID)
	require.NoError(t, err)
	assert.True(t, s.Credentials[0].BatchPending)
	assert.Equal(t, 1, batchRuns(t, owner, BatchAcceptTimeout+time.Minute))
}

func TestABlockedOwnerMarksNoOne(t *testing.T) {
	owner, s, _ := batchDrive(t, 1)
	owner.Blocked = true
	require.NoError(t, instance.Update(owner))
	require.NoError(t, s.SendInvitations(owner, nil))
	assert.False(t, s.Credentials[0].BatchPending)
}

// batchRuns counts the runs scheduled with this delay.
func batchRuns(t *testing.T, inst *instance.Instance, delay time.Duration) int {
	t.Helper()
	triggers, err := job.System().GetAllTriggers(inst)
	require.NoError(t, err)
	n := 0
	for _, tr := range triggers {
		if infos := tr.Infos(); infos.WorkerType == BatchAcceptWorker && infos.Arguments == delay.String() {
			n++
		}
	}
	return n
}

func TestSendInvitationsLeavesTheMarkedMembersToTheBatch(t *testing.T) {
	owner, s, recipients := batchDrive(t, 1)
	require.NoError(t, s.SendInvitations(owner, nil))
	// A repair call, which also schedules a run in case the chain was lost
	require.NoError(t, s.SendInvitations(owner, nil))
	assert.Equal(t, 2, batchRuns(t, owner, batchStartDelay))

	assert.True(t, s.Credentials[0].BatchPending)
	assert.Equal(t, MemberStatusMailNotSent, s.Members[1].Status)
	_, err := FindSharing(recipients[0], s.SID)
	assert.True(t, couchdb.IsNotFoundError(err), "no invitation on the recipient: %v", err)
}

func TestBatchSkipsARevokedMember(t *testing.T) {
	owner, s, recipients := batchDrive(t, 1)
	require.NoError(t, s.SendInvitations(owner, nil))
	s.Members[1].Status = MemberStatusRevoked
	require.NoError(t, couchdb.UpdateDoc(owner, s))

	s = runBatch(t, owner, s)
	assert.Equal(t, MemberStatusRevoked, s.Members[1].Status)
	assert.False(t, s.Credentials[0].BatchPending)
	_, err := FindSharing(recipients[0], s.SID)
	assert.True(t, couchdb.IsNotFoundError(err), "no invitation on the recipient: %v", err)
}

func TestBatchGivesABlockedMemberTheOrdinaryInvitation(t *testing.T) {
	owner, s, recipients := batchDrive(t, 1)
	require.NoError(t, s.SendInvitations(owner, nil))
	recipients[0].Blocked = true
	require.NoError(t, instance.Update(recipients[0]))

	s = runBatch(t, owner, s)
	assert.False(t, s.Credentials[0].BatchPending)
	// No instance answers its URL in this test: the invitation is a mail
	assert.Equal(t, MemberStatusPendingInvitation, s.Members[1].Status)
	_, err := FindSharing(recipients[0], s.SID)
	assert.True(t, couchdb.IsNotFoundError(err), "no invitation on the recipient: %v", err)
}
