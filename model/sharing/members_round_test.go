package sharing

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cozy/cozy-stack/client/auth"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	build "github.com/cozy/cozy-stack/pkg/config"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/couchdb/revision"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupMembersRound(t *testing.T) *instance.Instance {
	t.Helper()
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	previousMode := build.BuildMode
	build.BuildMode = build.ModeDev // to send the lists to the local test servers
	t.Cleanup(func() { build.BuildMode = previousMode })
	return testutils.NewSetup(t, t.Name()).GetTestInstance()
}

func membersTriggers(t *testing.T, inst *instance.Instance) int {
	t.Helper()
	triggers, err := job.System().GetAllTriggers(inst)
	require.NoError(t, err)
	n := 0
	for _, tr := range triggers {
		if tr.Infos().WorkerType == MembersWorker {
			n++
		}
	}
	return n
}

func TestNotifyRecipientsBatchesTheRoundsInAWindow(t *testing.T) {
	inst := setupMembersRound(t)
	s := &Sharing{SID: "window-" + inst.Domain, Owner: true}

	s.NotifyRecipients(inst)
	s.NotifyRecipients(inst)
	assert.Equal(t, 1, membersTriggers(t, inst), "one round per window")

	// The round closes the window when it starts
	config.GetConfig().CacheStorage.Clear(membersWindowKey(inst, s.SID))
	s.NotifyRecipients(inst)
	assert.Equal(t, 2, membersTriggers(t, inst))

	recipient := &Sharing{SID: "window-recipient-" + inst.Domain}
	recipient.NotifyRecipients(inst)
	assert.Equal(t, 2, membersTriggers(t, inst), "only the owner sends the list")
}

type membersBroker struct {
	job.Broker
	mu      sync.Mutex
	retries []int
}

func (b *membersBroker) PushJob(_ prefixer.Prefixer, req *job.JobRequest) (*job.Job, error) {
	var msg MembersMessage
	if err := req.Message.Unmarshal(&msg); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.retries = append(b.retries, msg.MemberIndex)
	return &job.Job{}, nil
}

func TestSendMembers(t *testing.T) {
	inst := setupMembersRound(t)
	var mu sync.Mutex
	var received []PutRecipientsParams
	recipient := func(status int) string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var params PutRecipientsParams
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&params))
			mu.Lock()
			received = append(received, params)
			mu.Unlock()
			w.WriteHeader(status)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	creds := Credentials{AccessToken: &auth.AccessToken{AccessToken: "token"}}
	s := &Sharing{
		Active: true, Owner: true,
		Members: []Member{
			{Status: MemberStatusOwner},
			{Status: MemberStatusReady, Email: "ok@example.net", Instance: recipient(http.StatusNoContent)},
			{Status: MemberStatusReady, Email: "down@example.net", Instance: recipient(http.StatusBadGateway)},
			{Status: MemberStatusReady, Email: "refused@example.net", Instance: recipient(http.StatusForbidden)},
			{Status: MemberStatusRevoked, Email: "revoked@example.net", Instance: recipient(http.StatusNoContent)},
		},
		Credentials: []Credentials{creds, creds, creds, creds},
	}
	require.NoError(t, couchdb.CreateDoc(inst, s))

	t.Run("Round", func(t *testing.T) {
		received = nil
		broker := &membersBroker{}
		require.NoError(t, SendMembers(t.Context(), inst, MembersMessage{SharingID: s.SID}, broker))
		require.Len(t, received, 3, "the revoked member gets no list")
		for _, params := range received {
			assert.Equal(t, revision.Generation(s.SRev), params.Revision)
			assert.Len(t, params.Members, len(s.Members))
		}
		assert.Equal(t, []int{2}, broker.retries, "only the unreachable recipient is retried")
	})

	t.Run("Retry", func(t *testing.T) {
		received = nil
		broker := &membersBroker{}
		require.Error(t, SendMembers(t.Context(), inst, MembersMessage{SharingID: s.SID, MemberIndex: 2}, broker),
			"the job system retries it")
		require.NoError(t, SendMembers(t.Context(), inst, MembersMessage{SharingID: s.SID, MemberIndex: 3}, broker),
			"a refusal is not retried")
		require.NoError(t, SendMembers(t.Context(), inst, MembersMessage{SharingID: s.SID, MemberIndex: 4}, broker))
		assert.Len(t, received, 2)
		assert.Empty(t, broker.retries)
	})
}

func TestUpdateRecipientsIgnoresAnOlderList(t *testing.T) {
	inst := setupMembersRound(t)
	s := &Sharing{
		Members:     []Member{{Status: MemberStatusOwner}, {Status: MemberStatusPendingInvitation}},
		Credentials: []Credentials{{AccessToken: &auth.AccessToken{}}},
	}
	require.NoError(t, couchdb.CreateDoc(inst, s))
	list := func(status string, rev int) PutRecipientsParams {
		return PutRecipientsParams{
			Members:  []Member{{Status: MemberStatusOwner}, {Status: status}},
			Revision: rev,
		}
	}

	require.NoError(t, s.UpdateRecipients(inst, list(MemberStatusReady, 5)))
	require.NoError(t, s.UpdateRecipients(inst, list(MemberStatusSeen, 4)))
	s, err := FindSharing(inst, s.SID)
	require.NoError(t, err)
	assert.Equal(t, MemberStatusReady, s.Members[1].Status, "an older list is ignored")
	assert.Equal(t, 5, s.MembersRevision)

	require.NoError(t, s.UpdateRecipients(inst, list(MemberStatusRevoked, 0)))
	assert.Equal(t, MemberStatusRevoked, s.Members[1].Status, "a list with no revision is applied")

	require.NoError(t, s.ChangeOwnerAddress(inst, APIMoved{NewInstance: "https://moved.example.net"}))
	require.NoError(t, s.UpdateRecipients(inst, list(MemberStatusSeen, 1)))
	assert.Equal(t, MemberStatusSeen, s.Members[1].Status, "the lists of a moved owner start again")
}

func TestSendMembersRefreshesTheTokensInParallel(t *testing.T) {
	inst := setupMembersRound(t)
	var puts atomic.Int32
	recipient := func() string {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/auth/access_token" {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "new-" + r.FormValue("client_id")})
				return
			}
			if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer new-") {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			puts.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}))
		t.Cleanup(srv.Close)
		return srv.URL
	}
	s := &Sharing{Active: true, Owner: true, Members: []Member{{Status: MemberStatusOwner}}}
	for i := 1; i <= 3; i++ {
		s.Members = append(s.Members, Member{Status: MemberStatusReady, Instance: recipient()})
		s.Credentials = append(s.Credentials, Credentials{
			Client:      &auth.Client{ClientID: fmt.Sprint(i)},
			AccessToken: &auth.AccessToken{AccessToken: "expired", RefreshToken: "refresh"},
		})
	}
	require.NoError(t, couchdb.CreateDoc(inst, s))

	require.NoError(t, SendMembers(t.Context(), inst, MembersMessage{SharingID: s.SID}, &membersBroker{}))
	assert.EqualValues(t, 3, puts.Load())
	s, err := FindSharing(inst, s.SID)
	require.NoError(t, err)
	for i, c := range s.Credentials {
		assert.Equal(t, fmt.Sprintf("new-%d", i+1), c.AccessToken.AccessToken, "the new token is saved")
	}
}

func TestSendMembersUsesTheSharecodeOfAPendingMember(t *testing.T) {
	inst := setupMembersRound(t)
	var authorization string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(srv.Close)
	// With no email, the code of the member is stored under its instance
	s := &Sharing{
		Active: true, Owner: true, PreviewPath: "/preview",
		Members:     []Member{{Status: MemberStatusOwner}, {Status: MemberStatusSeen, Instance: srv.URL}},
		Credentials: []Credentials{{}},
	}
	require.NoError(t, couchdb.CreateDoc(inst, s))
	perms, err := s.CreatePreviewPermissions(inst)
	require.NoError(t, err)

	require.NoError(t, SendMembers(t.Context(), inst, MembersMessage{SharingID: s.SID}, &membersBroker{}))
	require.NotEmpty(t, perms.Codes[srv.URL])
	assert.Equal(t, "Bearer "+perms.Codes[srv.URL], authorization)
}
