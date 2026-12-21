package sharing

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/crypto"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
		assert.True(t, s.Credentials[i].Batch)
		assert.Equal(t, MemberStatusMailNotSent, s.Members[i+1].Status)
	}
	assert.False(t, s.Credentials[external-1].Batch)
	assert.Equal(t, MemberStatusPendingInvitation, s.Members[external].Status)

	s = runBatch(t, owner, s)
	for i, r := range recipients {
		assert.Equal(t, MemberStatusReady, s.Members[i+1].Status)
		assert.False(t, s.Credentials[i].Batch)
		got, err := FindSharing(r, s.SID)
		require.NoError(t, err)
		assert.True(t, got.Active)
		assert.NotEmpty(t, got.ShortcutID)
		assert.NotEmpty(t, got.Credentials[0].DriveToken)
		// Each side holds the client that the other one issued
		assert.Equal(t, s.Credentials[i].Client.ClientID, got.Credentials[0].InboundClientID)
		assert.Equal(t, got.Credentials[0].Client.ClientID, s.Credentials[i].InboundClientID)
	}
}

func TestSendInvitationsLeavesTheMarkedMembersToTheBatch(t *testing.T) {
	owner, s, recipients := batchDrive(t, 1)
	require.NoError(t, s.SendInvitations(owner, nil))
	// A repair call
	require.NoError(t, s.SendInvitations(owner, nil))

	assert.True(t, s.Credentials[0].Batch)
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
	assert.False(t, s.Credentials[0].Batch)
	_, err := FindSharing(recipients[0], s.SID)
	assert.True(t, couchdb.IsNotFoundError(err), "no invitation on the recipient: %v", err)
}

func TestBatchGivesABlockedMemberTheOrdinaryInvitation(t *testing.T) {
	owner, s, recipients := batchDrive(t, 1)
	require.NoError(t, s.SendInvitations(owner, nil))
	recipients[0].Blocked = true
	require.NoError(t, instance.Update(recipients[0]))

	s = runBatch(t, owner, s)
	assert.False(t, s.Credentials[0].Batch)
	// No instance answers its URL in this test: the invitation is a mail
	assert.Equal(t, MemberStatusPendingInvitation, s.Members[1].Status)
	_, err := FindSharing(recipients[0], s.SID)
	assert.True(t, couchdb.IsNotFoundError(err), "no invitation on the recipient: %v", err)
}
