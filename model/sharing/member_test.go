package sharing

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/client/auth"
	"github.com/cozy/cozy-stack/client/request"
	"github.com/cozy/cozy-stack/model/contact"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/oauth"
	"github.com/cozy/cozy-stack/model/permission"
	build "github.com/cozy/cozy-stack/pkg/config"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/couchdb/mango"
	"github.com/cozy/cozy-stack/pkg/jsonapi"
	"github.com/cozy/cozy-stack/pkg/limits"
	"github.com/cozy/cozy-stack/pkg/lock"
	"github.com/cozy/cozy-stack/pkg/mail"
	"github.com/cozy/cozy-stack/pkg/messaging"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/pkg/safehttp"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestShouldRetryDelegatedRequest(t *testing.T) {
	tests := []struct {
		name     string
		response *http.Response
		expected bool
	}{
		{name: "missing response"},
		{name: "unauthorized", response: &http.Response{StatusCode: http.StatusUnauthorized}, expected: true},
		{name: "forbidden", response: &http.Response{StatusCode: http.StatusForbidden}, expected: true},
		{name: "moved", response: &http.Response{StatusCode: http.StatusGone}, expected: true},
		{name: "bad request", response: &http.Response{StatusCode: http.StatusBadRequest}},
		{name: "conflict", response: &http.Response{StatusCode: http.StatusConflict}},
		{name: "not found", response: &http.Response{StatusCode: http.StatusNotFound}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.expected, shouldRetryDelegatedRequest(tt.response))
		})
	}
}

func TestPreserveDelegatedResponseError(t *testing.T) {
	t.Run("prefers the response returned after token refresh", func(t *testing.T) {
		preRefreshRes := &http.Response{StatusCode: http.StatusUnauthorized}
		preRefreshErr := &request.Error{Detail: `{"errors":[{"status":"401","title":"Unauthorized"}]}`}
		res := &http.Response{StatusCode: http.StatusConflict}
		err := &request.Error{Detail: `{"errors":[{"status":"409","title":"Conflict","detail":"already active"}]}`}

		got := preserveDelegatedResponseError(res, err, preRefreshRes, preRefreshErr)

		var apiErr *jsonapi.Error
		require.ErrorAs(t, got, &apiErr)
		require.Equal(t, http.StatusConflict, apiErr.Status)
		require.Equal(t, "already active", apiErr.Detail)
	})

	t.Run("falls back to the pre-refresh response when refresh fails", func(t *testing.T) {
		preRefreshRes := &http.Response{StatusCode: http.StatusForbidden}
		preRefreshErr := &request.Error{Detail: `{"errors":[{"status":"403","title":"Forbidden","detail":"read only"}]}`}
		refreshErr := fmt.Errorf("refresh failed")

		got := preserveDelegatedResponseError(nil, refreshErr, preRefreshRes, preRefreshErr)

		var apiErr *jsonapi.Error
		require.ErrorAs(t, got, &apiErr)
		require.Equal(t, http.StatusForbidden, apiErr.Status)
		require.Equal(t, "read only", apiErr.Detail)
	})
}

// TestSendDelegatedReaddsRevokedGroup checks that a group revoked on the
// local copy is re-added by SendDelegated, as the sharer does in AddGroup,
// so that the group indexes stay aligned between the two sides.
func TestSendDelegatedReaddsRevokedGroup(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()

	// safehttp blocks loopback addresses outside dev mode; enable it so the
	// in-memory httptest server is reachable.
	oldBuildMode := build.BuildMode
	build.BuildMode = build.ModeDev
	t.Cleanup(func() { build.BuildMode = oldBuildMode })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{}"))
	}))
	defer srv.Close()

	now := time.Now()
	s := &Sharing{
		Active: true,
		Members: []Member{
			{Status: MemberStatusOwner, Instance: srv.URL},
			{Status: MemberStatusReady, Instance: "https://" + inst.Domain},
		},
		Credentials: []Credentials{{
			AccessToken: &auth.AccessToken{AccessToken: "test-token"},
		}},
		Groups: []Group{{
			ID:      "team-id",
			Name:    "Team",
			AddedBy: 1,
			Revoked: true,
		}},
		CreatedAt: now,
		UpdatedAt: now,
	}
	require.NoError(t, couchdb.CreateDoc(inst, s))

	api := &APIDelegateAddContacts{groups: []Group{{ID: "team-id", Name: "Team"}}}
	require.NoError(t, s.SendDelegated(inst, api))

	require.Len(t, s.Groups, 2)
	assert.True(t, s.Groups[0].Revoked)
	assert.Equal(t, "team-id", s.Groups[1].ID)
	assert.False(t, s.Groups[1].Revoked)
	assert.Equal(t, 1, s.Groups[1].AddedBy)
}

func TestReadOnlyFlagRejectsBrokenRecipientCredentials(t *testing.T) {
	cases := []struct {
		name     string
		readOnly bool
		run      func(*Sharing) error
	}{
		{
			name: "add",
			run:  func(s *Sharing) error { return s.AddReadOnlyFlag(nil, 1) },
		},
		{
			name:     "remove",
			readOnly: true,
			run:      func(s *Sharing) error { return s.RemoveReadOnlyFlag(nil, 1) },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &Sharing{
				SID:   "sharing-id",
				Owner: true,
				Members: []Member{
					{Status: MemberStatusOwner, Instance: "https://owner.example.test"},
					{Status: MemberStatusReady, Instance: "https://recipient.example.test", ReadOnly: tc.readOnly},
				},
				Credentials: []Credentials{{}},
			}

			err := tc.run(s)

			require.ErrorIs(t, err, ErrInvalidSharing)
			require.Equal(t, tc.readOnly, s.Members[1].ReadOnly)
		})
	}
}

func TestDelegateReadOnlyFlagRejectsBrokenOwnerCredentials(t *testing.T) {
	validToken := &auth.AccessToken{AccessToken: "token"}
	cases := []struct {
		name    string
		index   int
		sharing func() *Sharing
		wantErr error
	}{
		{
			name:  "invalid index",
			index: 0,
			sharing: func() *Sharing {
				return &Sharing{
					Members: []Member{
						{Instance: "https://owner.example.test"},
						{Instance: "https://recipient.example.test"},
					},
					Credentials: []Credentials{{AccessToken: validToken}},
				}
			},
			wantErr: ErrMemberNotFound,
		},
		{
			name:  "missing credentials",
			index: 1,
			sharing: func() *Sharing {
				return &Sharing{
					Members: []Member{
						{Instance: "https://owner.example.test"},
						{Instance: "https://recipient.example.test"},
					},
				}
			},
			wantErr: ErrInvalidSharing,
		},
		{
			name:  "nil access token",
			index: 1,
			sharing: func() *Sharing {
				return &Sharing{
					Members: []Member{
						{Instance: "https://owner.example.test"},
						{Instance: "https://recipient.example.test"},
					},
					Credentials: []Credentials{{Client: &auth.Client{ClientID: "client-id"}}},
				}
			},
			wantErr: ErrInvalidSharing,
		},
		{
			name:  "missing owner instance",
			index: 1,
			sharing: func() *Sharing {
				return &Sharing{
					Members: []Member{
						{},
						{Instance: "https://recipient.example.test"},
					},
					Credentials: []Credentials{{AccessToken: validToken}},
				}
			},
			wantErr: ErrInvalidSharing,
		},
	}

	methods := map[string]func(*Sharing, int) error{
		"add":    func(s *Sharing, i int) error { return s.DelegateAddReadOnlyFlag(nil, i) },
		"remove": func(s *Sharing, i int) error { return s.DelegateRemoveReadOnlyFlag(nil, i) },
	}

	for _, tc := range cases {
		for name, run := range methods {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				require.ErrorIs(t, run(tc.sharing(), tc.index), tc.wantErr)
			})
		}
	}
}

// The app of a recipient gets the 403 of the owner, not a 500.
func TestDelegateReadOnlyFlagKeepsTheOwnerRefusal(t *testing.T) {
	oldBuildMode := build.BuildMode
	build.BuildMode = build.ModeDev
	t.Cleanup(func() { build.BuildMode = oldBuildMode })

	owner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", jsonapi.ContentType)
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"errors":[{"status":"403","title":"Forbidden"}]}`))
	}))
	defer owner.Close()

	s := &Sharing{
		SID:         "sharing-refused",
		Members:     []Member{{Instance: owner.URL}, {}, {}},
		Credentials: []Credentials{{AccessToken: &auth.AccessToken{AccessToken: "token"}}},
	}
	methods := map[string]func(*Sharing, int) error{
		"add":    func(s *Sharing, i int) error { return s.DelegateAddReadOnlyFlag(nil, i) },
		"remove": func(s *Sharing, i int) error { return s.DelegateRemoveReadOnlyFlag(nil, i) },
	}
	for name, run := range methods {
		var jerr *jsonapi.Error
		require.ErrorAs(t, run(s, 2), &jerr, name)
		require.Equal(t, http.StatusForbidden, jerr.Status, name)
	}
}

func TestReadOnlyFlagUpdatesPendingRecipientLocally(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	require.NoError(t, couchdb.ResetDB(inst, consts.Sharings))

	cases := []struct {
		name     string
		status   string
		readOnly bool
		update   func(*Sharing) error
		want     bool
	}{
		{
			name:   "add pending invitation",
			status: MemberStatusPendingInvitation,
			update: func(s *Sharing) error {
				return s.AddReadOnlyFlag(inst, 1)
			},
			want: true,
		},
		{
			name:     "remove pending invitation",
			status:   MemberStatusPendingInvitation,
			readOnly: true,
			update: func(s *Sharing) error {
				return s.RemoveReadOnlyFlag(inst, 1)
			},
		},
		{
			name:   "add seen invitation",
			status: MemberStatusSeen,
			update: func(s *Sharing) error {
				return s.AddReadOnlyFlag(inst, 1)
			},
			want: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &Sharing{
				SID:   "sharing-" + strings.ReplaceAll(tc.name, " ", "-"),
				Owner: true,
				Members: []Member{
					{Status: MemberStatusOwner, Instance: "https://owner.example.test"},
					{
						Status:   tc.status,
						Email:    "recipient@example.test",
						Instance: "https://recipient.example.test",
						ReadOnly: tc.readOnly,
					},
				},
				Credentials: []Credentials{{State: "state"}},
			}
			require.NoError(t, couchdb.CreateNamedDoc(inst, s))

			err := tc.update(s)

			require.NoError(t, err)
			require.Equal(t, tc.want, s.Members[1].ReadOnly)
			stored, err := FindSharing(inst, s.SID)
			require.NoError(t, err)
			require.Equal(t, tc.status, stored.Members[1].Status)
			require.Equal(t, tc.want, stored.Members[1].ReadOnly)
			require.Nil(t, stored.Credentials[0].AccessToken)
		})
	}
}

// TestAddReadOnlyFlagSendsReadOnlyRefreshToken checks that a recipient made
// read-only can still renew its token, with a read-only scope, to call the
// sharer later (e.g. to open an office document created by the sharer).
func TestAddReadOnlyFlagSendsReadOnlyRefreshToken(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()

	// safehttp blocks loopback addresses outside dev mode; enable it so the
	// in-memory httptest server is reachable.
	oldBuildMode := build.BuildMode
	build.BuildMode = build.ModeDev
	t.Cleanup(func() { build.BuildMode = oldBuildMode })

	var received struct {
		Data struct {
			Attributes Credentials `json:"attributes"`
		} `json:"data"`
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	s := &Sharing{
		SID:    "sharing-readonly-refresh",
		Owner:  true,
		Active: true,
		Members: []Member{
			{Status: MemberStatusOwner, Instance: "https://" + inst.Domain},
			{Status: MemberStatusReady, Email: "recipient@example.test", Instance: srv.URL},
		},
	}
	old, err := CreateOAuthClient(inst, &s.Members[1])
	require.NoError(t, err)
	s.Credentials = []Credentials{{
		AccessToken:     &auth.AccessToken{AccessToken: "token"},
		InboundClientID: old.ClientID,
	}}
	require.NoError(t, couchdb.CreateNamedDoc(inst, s))

	require.NoError(t, s.AddReadOnlyFlag(inst, 1))
	require.True(t, s.Members[1].ReadOnly)

	// The old client gave every verb, with a refresh token that never expires.
	_, err = oauth.FindClient(inst, old.ClientID)
	require.True(t, couchdb.IsNotFoundError(err), "the old client must be deleted, got %v", err)

	sent := received.Data.Attributes
	require.NotNil(t, sent.Client)
	require.NotNil(t, sent.AccessToken)
	require.NotEmpty(t, sent.AccessToken.RefreshToken)

	cli, err := oauth.FindClient(inst, sent.Client.ClientID)
	require.NoError(t, err)
	claims, ok := cli.ValidToken(inst, consts.RefreshTokenAudience, sent.AccessToken.RefreshToken)
	require.True(t, ok)
	require.Equal(t, consts.Sharings+":GET:"+s.SID, claims.Scope)
}

// The owner of a drive sets a ready member read-only, through her instance:
// the change is told once, read-only; a failed call tells nothing.
func TestTheReadOnlyFlagOfAReadyDriveMemberIsTold(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	oldBuildMode := build.BuildMode
	build.BuildMode = build.ModeDev
	t.Cleanup(func() { build.BuildMode = oldBuildMode })
	withMemberEvents(t)
	var told []Member
	OnDriveMemberChange = func(_ *instance.Instance, _ *Sharing, change MemberChange, m Member, _ time.Time) {
		require.Equal(t, MemberUpdated, change)
		told = append(told, m)
	}
	t.Cleanup(func() { OnDriveMemberChange = nil })

	status := http.StatusNoContent
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	defer srv.Close()
	newDrive := func(sid string) *Sharing {
		s := &Sharing{SID: sid, Owner: true, Active: true, Drive: true, Members: []Member{
			{Status: MemberStatusOwner, Instance: "https://" + inst.Domain},
			{Status: MemberStatusReady, Email: "bob@example.test", Instance: srv.URL},
		}}
		cli, err := CreateOAuthClient(inst, &s.Members[1])
		require.NoError(t, err)
		s.Credentials = []Credentials{{AccessToken: &auth.AccessToken{AccessToken: "token"}, InboundClientID: cli.ClientID}}
		require.NoError(t, couchdb.CreateNamedDoc(inst, s))
		return s
	}

	require.NoError(t, newDrive("drive-readonly-told").AddReadOnlyFlag(inst, 1))
	require.Len(t, told, 1)
	require.True(t, told[0].ReadOnly)

	status = http.StatusInternalServerError
	require.Error(t, newDrive("drive-readonly-failed").AddReadOnlyFlag(inst, 1))
	require.Len(t, told, 1, "a failed call tells nothing")
}

func TestProcessAnswerRejectsBrokenPayloads(t *testing.T) {
	validToken := &auth.AccessToken{AccessToken: "token"}
	validClient := &auth.Client{ClientID: "client-id"}

	cases := []struct {
		name  string
		creds *APICredentials
	}{
		{name: "nil payload"},
		{name: "missing embedded credentials", creds: &APICredentials{}},
		{name: "missing client", creds: &APICredentials{Credentials: &Credentials{State: "state", AccessToken: validToken}}},
		{name: "missing access token", creds: &APICredentials{Credentials: &Credentials{State: "state", Client: validClient}}},
		{name: "empty access token", creds: &APICredentials{Credentials: &Credentials{State: "state", Client: validClient, AccessToken: &auth.AccessToken{}}}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &Sharing{
				SID:   "sharing-id",
				Owner: true,
				Members: []Member{
					{Status: MemberStatusOwner},
					{Status: MemberStatusPendingInvitation},
				},
				Credentials: []Credentials{{State: "state"}},
			}

			_, err := s.ProcessAnswer(nil, tc.creds)

			require.ErrorIs(t, err, ErrInvalidSharing)
			require.Equal(t, MemberStatusPendingInvitation, s.Members[1].Status)
			require.Nil(t, s.Credentials[0].Client)
			require.Nil(t, s.Credentials[0].AccessToken)
		})
	}
}

func TestProcessAnswerTwice(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	require.NoError(t, safehttp.SetTrustedPrivateNetworks([]string{"127.0.0.0/8"}))
	t.Cleanup(func() { _ = safehttp.SetTrustedPrivateNetworks(nil) })

	// The instance of the member refreshes the tokens that it has issued.
	scopes := map[string]string{}
	member := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scope, ok := scopes[r.FormValue("client_id")]
		if r.URL.Path != "/auth/access_token" || !ok {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid refresh token"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "refreshed", "scope": scope})
	}))
	t.Cleanup(member.Close)

	answer := func(name string) *APICredentials {
		return &APICredentials{Credentials: &Credentials{
			State:       "state",
			Client:      &auth.Client{ClientID: name},
			AccessToken: &auth.AccessToken{AccessToken: name, RefreshToken: name},
		}}
	}
	newSharing := func() *Sharing {
		s := &Sharing{
			Owner: true,
			Members: []Member{
				{Status: MemberStatusOwner},
				{Status: MemberStatusPendingInvitation, Email: "bob@example.net", Instance: member.URL},
			},
			Credentials: []Credentials{{State: "state", XorKey: MakeXorKey()}},
		}
		require.NoError(t, couchdb.CreateDoc(inst, s))
		return s
	}
	find := func(s *Sharing) *Sharing {
		found, err := FindSharing(inst, s.SID)
		require.NoError(t, err)
		return found
	}
	checkKept := func(s *Sharing, name string) {
		found := find(s)
		require.Equal(t, MemberStatusReady, found.Members[1].Status)
		require.Equal(t, name, found.Credentials[0].Client.ClientID)
		require.Equal(t, name, found.Credentials[0].AccessToken.AccessToken)
	}

	t.Run("by someone else", func(t *testing.T) {
		s := newSharing()
		_, err := s.ProcessAnswer(inst, answer("first"))
		require.NoError(t, err)

		scopes["other-scope"] = consts.Sharings + ":ALL:another-sharing"
		for _, name := range []string{"forged", "other-scope"} {
			ac, err := find(s).ProcessAnswer(inst, answer(name))
			require.ErrorIs(t, err, ErrAlreadyAccepted, name)
			require.Nil(t, ac)
			checkKept(s, "first")
		}
	})

	t.Run("by the member", func(t *testing.T) {
		s := newSharing()
		_, err := s.ProcessAnswer(inst, answer("first"))
		require.NoError(t, err)
		lost := find(s).Credentials[0].InboundClientID

		scopes["retry"] = consts.Sharings + ":ALL:" + s.SID
		ac, err := find(s).ProcessAnswer(inst, answer("retry"))
		require.NoError(t, err)
		checkKept(s, "retry")
		require.Equal(t, ac.Client.ClientID, find(s).Credentials[0].InboundClientID)
		_, err = oauth.FindClient(inst, lost)
		require.True(t, couchdb.IsNotFoundError(err))
	})

	t.Run("by the member, in a drive, is told once", func(t *testing.T) {
		withMemberEvents(t)
		var changes []MemberChange
		OnDriveMemberChange = func(_ *instance.Instance, _ *Sharing, change MemberChange, _ Member, _ time.Time) {
			changes = append(changes, change)
		}
		t.Cleanup(func() { OnDriveMemberChange = nil })
		s := newSharing()
		s.Drive = true
		require.NoError(t, couchdb.UpdateDoc(inst, s))
		_, err := s.ProcessAnswer(inst, answer("first"))
		require.NoError(t, err)

		scopes["again"] = consts.Sharings + ":ALL:" + s.SID
		_, err = find(s).ProcessAnswer(inst, answer("again"))
		require.NoError(t, err)
		require.Equal(t, []MemberChange{MemberAdded}, changes, "the answer given again adds nobody")
	})

	countClients := func() int {
		clients, _, err := oauth.GetAll(inst, 100, "")
		require.NoError(t, err)
		return len(clients)
	}

	t.Run("in parallel", func(t *testing.T) {
		s := newSharing()
		stale := find(s)
		_, err := s.ProcessAnswer(inst, answer("first"))
		require.NoError(t, err)

		before := countClients()
		ac, err := stale.ProcessAnswer(inst, answer("second"))
		require.ErrorIs(t, err, ErrAlreadyAccepted)
		require.Nil(t, ac)
		checkKept(s, "first")
		require.Equal(t, before, countClients(), "the client of the refused answer is deleted")
	})

	t.Run("a second answer that is not saved", func(t *testing.T) {
		deadline := answerDeadline
		answerDeadline = 200 * time.Millisecond
		t.Cleanup(func() { answerDeadline = deadline })
		s := newSharing()
		ac, err := s.ProcessAnswer(inst, answer("first"))
		require.NoError(t, err)
		old := find(s).Credentials[0].InboundClientID
		mu := s.ownerAnswersLock(inst)
		require.NoError(t, mu.Lock())
		defer mu.Unlock()

		scopes["retry"] = consts.Sharings + ":ALL:" + s.SID
		before := countClients()
		_, err = find(s).ProcessAnswer(inst, answer("retry"))
		require.ErrorIs(t, err, lock.ErrTooManyRetries)

		require.Equal(t, before, countClients())
		require.Equal(t, old, find(s).Credentials[0].InboundClientID)
		cli, err := oauth.FindClient(inst, old)
		require.NoError(t, err, "the member still syncs with the client of the first answer")
		cli.CouchID = cli.ClientID
		_, valid := cli.ValidToken(inst, consts.AccessTokenAudience, ac.AccessToken.AccessToken)
		require.True(t, valid)
	})

	t.Run("set read-only meanwhile", func(t *testing.T) {
		s := newSharing()
		stale := find(s)
		require.NoError(t, find(s).AddReadOnlyFlag(inst, 1))

		before := countClients()
		ac, err := stale.ProcessAnswer(inst, answer("first"))
		require.ErrorIs(t, err, ErrAlreadyAccepted, "the token was made for a member who can write")
		require.Nil(t, ac)
		require.True(t, find(s).Members[1].ReadOnly)
		require.Equal(t, before, countClients())

		ac, err = find(s).ProcessAnswer(inst, answer("second"))
		require.NoError(t, err)
		require.Equal(t, consts.Sharings+":GET:"+s.SID, ac.AccessToken.Scope)
		require.True(t, find(s).Members[1].ReadOnly)
	})

	t.Run("member changed meanwhile", func(t *testing.T) {
		s := newSharing()
		stale := find(s)
		changed := find(s)
		changed.Members[1].Name = "Bob"
		changed.Members[1].Groups = []int{0}
		require.NoError(t, couchdb.UpdateDoc(inst, changed))

		_, err := stale.ProcessAnswer(inst, answer("first"))
		require.NoError(t, err)
		checkKept(s, "first")
		require.Equal(t, "Bob", find(s).Members[1].Name)
		require.Equal(t, []int{0}, find(s).Members[1].Groups)
	})

	// A second answer whose previous client cannot be deleted.
	answerTwice := func(t *testing.T) (*Sharing, string) {
		s := newSharing()
		_, err := s.ProcessAnswer(inst, answer("first"))
		require.NoError(t, err)
		old := find(s).Credentials[0].InboundClientID

		deleteClient = func(inst *instance.Instance, clientID string) error {
			if clientID == old {
				return errors.New("couchdb is down")
			}
			return deleteClientByID(inst, clientID)
		}
		defer func() { deleteClient = deleteClientByID }()
		scopes["retry"] = consts.Sharings + ":ALL:" + s.SID
		_, err = find(s).ProcessAnswer(inst, answer("retry"))
		require.NoError(t, err, "the answer is saved")
		return s, old
	}

	t.Run("previous client not deleted, then revoked", func(t *testing.T) {
		before := countClients()
		s, _ := answerTwice(t)
		require.Equal(t, before+2, countClients())

		require.NoError(t, find(s).RevokeMember(inst, 1))
		require.Equal(t, before, countClients())
	})

	t.Run("revoked while the previous client cannot be deleted", func(t *testing.T) {
		before := countClients()
		s, old := answerTwice(t)
		current := find(s).Credentials[0].InboundClientID

		deleteClient = func(inst *instance.Instance, clientID string) error {
			if clientID == old {
				return errors.New("couchdb is down")
			}
			return deleteClientByID(inst, clientID)
		}
		defer func() { deleteClient = deleteClientByID }()
		require.Error(t, find(s).RevokeMember(inst, 1))
		_, err := oauth.FindClient(inst, current)
		require.True(t, couchdb.IsNotFoundError(err), "the access of the member is cut, got %v", err)

		deleteClient = deleteClientByID
		require.NoError(t, find(s).RevokeMember(inst, 1))
		require.Equal(t, before, countClients())
	})

	t.Run("previous client not deleted, then answered again", func(t *testing.T) {
		s, old := answerTwice(t)

		scopes["again"] = consts.Sharings + ":ALL:" + s.SID
		_, err := find(s).ProcessAnswer(inst, answer("again"))
		require.NoError(t, err)

		_, err = oauth.FindClient(inst, old)
		require.True(t, couchdb.IsNotFoundError(err), "got %v", err)
		require.Empty(t, find(s).Credentials[0].PreviousInboundClientIDs)
	})

	t.Run("credentials saved without previous clients", func(t *testing.T) {
		before := countClients()
		s := newSharing()
		_, err := s.ProcessAnswer(inst, answer("first"))
		require.NoError(t, err)
		var doc couchdb.JSONDoc
		require.NoError(t, couchdb.GetDoc(inst, consts.Sharings, s.SID, &doc))
		require.NotContains(t, doc.M["credentials"].([]interface{})[0], "previous_inbound_client_ids")

		require.NoError(t, find(s).RevokeMember(inst, 1))
		require.Equal(t, before, countClients())
	})

	t.Run("revoked meanwhile", func(t *testing.T) {
		s := newSharing()
		stale := find(s)
		require.NoError(t, find(s).RevokeMember(inst, 1))

		_, err := stale.ProcessAnswer(inst, answer("first"))
		require.ErrorIs(t, err, ErrAlreadyAccepted)
		require.Equal(t, MemberStatusRevoked, find(s).Members[1].Status)
		require.Equal(t, Credentials{}, find(s).Credentials[0])
	})

	t.Run("two members in parallel", func(t *testing.T) {
		s := newSharing()
		s.Members = append(s.Members, Member{Status: MemberStatusPendingInvitation, Email: "carol@example.net", Instance: member.URL})
		s.Credentials = append(s.Credentials, Credentials{State: "other-state", XorKey: MakeXorKey()})
		require.NoError(t, couchdb.UpdateDoc(inst, s))
		stale := find(s)
		_, err := s.ProcessAnswer(inst, answer("first"))
		require.NoError(t, err)

		other := answer("carol")
		other.State = "other-state"
		_, err = stale.ProcessAnswer(inst, other)
		require.NoError(t, err)
		checkKept(s, "first")
		require.Equal(t, MemberStatusReady, find(s).Members[2].Status)
		require.Equal(t, "carol", find(s).Credentials[1].Client.ClientID)
	})

	t.Run("many members at once", func(t *testing.T) {
		const n = 20
		s := newSharing()
		for k := 1; k < n; k++ {
			s.Members = append(s.Members, Member{Status: MemberStatusPendingInvitation, Email: fmt.Sprintf("m%d@example.net", k), Instance: member.URL})
			s.Credentials = append(s.Credentials, Credentials{State: fmt.Sprintf("state-%d", k), XorKey: MakeXorKey()})
		}
		require.NoError(t, couchdb.UpdateDoc(inst, s))

		before := countClients()
		acs := make([]*APICredentials, n)
		errs := make([]error, n)
		var wg sync.WaitGroup
		for k := range errs {
			loaded, creds := find(s), answer(fmt.Sprintf("m%d", k))
			creds.State = loaded.Credentials[k].State
			wg.Add(1)
			go func() {
				defer wg.Done()
				acs[k], errs[k] = loaded.ProcessAnswer(inst, creds)
			}()
		}
		wg.Wait()

		for k, err := range errs {
			require.NoError(t, err, "member %d", k)
		}
		saved := find(s)
		for k, ac := range acs {
			require.Equal(t, MemberStatusReady, saved.Members[k+1].Status)
			require.Equal(t, fmt.Sprintf("m%d", k), saved.Credentials[k].Client.ClientID)
			require.Equal(t, ac.Client.ClientID, saved.Credentials[k].InboundClientID)
		}
		require.Equal(t, before+n, countClients())
	})

	t.Run("owner too busy to answer in time", func(t *testing.T) {
		require.Less(t, answerDeadline, safehttp.DefaultClient.Timeout)
		deadline := answerDeadline
		answerDeadline = 200 * time.Millisecond
		t.Cleanup(func() { answerDeadline = deadline })
		s := newSharing()
		mu := s.ownerAnswersLock(inst)
		require.NoError(t, mu.Lock())
		release := sync.OnceFunc(mu.Unlock)
		defer release()

		before := countClients()
		loaded := find(s)
		done := make(chan error, 1)
		go func() {
			_, err := loaded.ProcessAnswer(inst, answer("first"))
			done <- err
		}()
		select {
		case err := <-done:
			require.ErrorIs(t, err, lock.ErrTooManyRetries)
		case <-time.After(5 * time.Second):
			require.Fail(t, "the answer waits for the lock past its deadline")
		}
		require.Equal(t, before, countClients(), "the client of the unsaved answer is deleted")

		release()
		require.Equal(t, MemberStatusPendingInvitation, find(s).Members[1].Status)
	})

	t.Run("bitwarden failure after the save", func(t *testing.T) {
		s := newSharing()
		s.Rules = []Rule{{Title: "org", DocType: consts.BitwardenOrganizations, Values: []string{"missing-org"}}}
		require.NoError(t, couchdb.UpdateDoc(inst, s))
		creds := answer("first")
		creds.Bitwarden = &APIBitwarden{UserID: "bob"}

		_, err := s.ProcessAnswer(inst, creds)

		// The bare sentinel: a CouchDB error would be read as a refused answer,
		// and its detail would reach the member.
		require.Equal(t, ErrInternalServerError, err)
		checkKept(s, "first")
	})

	t.Run("member out of reach", func(t *testing.T) {
		s := newSharing()
		_, err := s.ProcessAnswer(inst, answer("first"))
		require.NoError(t, err)
		unreachable := find(s)
		unreachable.Members[1].Instance = "http://127.0.0.1:1"
		require.NoError(t, couchdb.UpdateDoc(inst, unreachable))

		_, err = find(s).ProcessAnswer(inst, answer("retry"))
		require.ErrorIs(t, err, ErrRequestFailed)
		checkKept(s, "first")
	})

	t.Run("revoked then invited again", func(t *testing.T) {
		s := newSharing()
		_, err := s.ProcessAnswer(inst, answer("first"))
		require.NoError(t, err)
		revoked := find(s)
		require.NoError(t, revoked.RevokeMember(inst, 1))

		_, err = find(s).ProcessAnswer(inst, answer("old link"))
		require.ErrorIs(t, err, ErrMemberNotFound)

		again := find(s)
		state, _, err := again.addMember(inst, Member{Status: MemberStatusPendingInvitation, Email: "bob@example.net", Instance: member.URL})
		require.NoError(t, err)
		require.NoError(t, couchdb.UpdateDoc(inst, again))
		creds := answer("new link")
		creds.State = state
		_, err = find(s).ProcessAnswer(inst, creds)
		require.NoError(t, err)
		checkKept(s, "new link")
	})

	t.Run("ready by a delegated invitation", func(t *testing.T) {
		s := newSharing()
		s.Members[1].Status = MemberStatusReady
		require.NoError(t, couchdb.UpdateDoc(inst, s))
		_, err := s.ProcessAnswer(inst, answer("first"))
		require.NoError(t, err)
		checkKept(s, "first")
	})
}

func TestAcceptKeepsTheClientUnlessRefused(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	require.NoError(t, safehttp.SetTrustedPrivateNetworks([]string{"127.0.0.0/8"}))
	t.Cleanup(func() { _ = safehttp.SetTrustedPrivateNetworks(nil) })
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()

	countClients := func() int {
		clients, _, err := oauth.GetAll(inst, 100, "")
		require.NoError(t, err)
		return len(clients)
	}
	// After any failure but a 409, the owner may have saved the answer.
	for status, kept := range map[int]int{
		http.StatusConflict:            0,
		http.StatusInternalServerError: 1,
		http.StatusServiceUnavailable:  1,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			owner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
			}))
			t.Cleanup(owner.Close)
			s := &Sharing{
				Members:     []Member{{Status: MemberStatusOwner, Instance: owner.URL}, {Status: MemberStatusPendingInvitation, Instance: inst.PageURL("", nil)}},
				Credentials: []Credentials{{State: "state"}},
			}
			require.NoError(t, couchdb.CreateDoc(inst, s))

			before := countClients()
			require.ErrorIs(t, s.Accept(inst, "state"), ErrRequestFailed)
			require.Equal(t, before+kept, countClients())
		})
	}

	// The response is read before the recipient is set up.
	t.Run("UnreadableResponse", func(t *testing.T) {
		owner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", jsonapi.ContentType)
			_, _ = w.Write([]byte(`{"data":`))
		}))
		t.Cleanup(owner.Close)
		s := &Sharing{
			Members:     []Member{{Status: MemberStatusOwner, Instance: owner.URL}, {Status: MemberStatusPendingInvitation, Instance: inst.PageURL("", nil)}},
			Credentials: []Credentials{{State: "state"}},
			Rules:       []Rule{{Title: "folder", DocType: consts.Files, Values: []string{"unreadable-folder"}}},
		}
		require.NoError(t, couchdb.CreateDoc(inst, s))
		triggers, err := job.System().GetAllTriggers(inst)
		require.NoError(t, err)

		require.ErrorIs(t, s.Accept(inst, "state"), ErrRequestFailed)
		stored, err := FindSharing(inst, s.SID)
		require.NoError(t, err)
		assert.False(t, stored.Active)
		assert.Equal(t, MemberStatusPendingInvitation, stored.Members[1].Status)
		after, err := job.System().GetAllTriggers(inst)
		require.NoError(t, err)
		assert.Len(t, after, len(triggers))
	})
}

func TestDowngradeToReadOnlyRejectsBrokenPayload(t *testing.T) {
	validToken := &auth.AccessToken{AccessToken: "token"}
	validClient := &auth.Client{ClientID: "client-id"}
	s := &Sharing{
		Members: []Member{
			{Instance: "https://owner.example.test"},
			{Instance: "https://recipient.example.test"},
		},
		Credentials: []Credentials{{Client: validClient, AccessToken: validToken}},
	}

	err := s.DowngradeToReadOnly(nil, &APICredentials{Credentials: &Credentials{Client: validClient}})

	require.ErrorIs(t, err, ErrInvalidSharing)
	require.False(t, s.Members[1].ReadOnly)
	require.Same(t, validToken, s.Credentials[0].AccessToken)
}

func TestUpgradeToReadWriteRejectsBrokenPayload(t *testing.T) {
	validToken := &auth.AccessToken{AccessToken: "token"}
	validClient := &auth.Client{ClientID: "client-id"}
	s := &Sharing{
		Members: []Member{
			{Instance: "https://owner.example.test"},
			{Instance: "https://recipient.example.test", ReadOnly: true},
		},
		Credentials: []Credentials{{Client: validClient, AccessToken: validToken}},
	}

	err := s.UpgradeToReadWrite(nil, &APICredentials{Credentials: &Credentials{Client: validClient}})

	require.ErrorIs(t, err, ErrInvalidSharing)
	require.True(t, s.Members[1].ReadOnly)
	require.Same(t, validToken, s.Credentials[0].AccessToken)
}

func TestCheckSharingCredentialsReportsRecipientGaps(t *testing.T) {
	s := &Sharing{
		SID:    "sharing-id",
		Active: true,
		Owner:  false,
		Members: []Member{
			{Instance: "https://owner.example.test"},
			{Instance: "https://recipient.example.test"},
		},
		Credentials: []Credentials{{}},
	}

	checks := s.checkSharingCredentials()

	requireCheck(t, checks, "missing_oauth_client", false)
	requireCheck(t, checks, "missing_access_token", false)
}

func TestCheckSharingCredentialsReportsOwnerMismatchedCount(t *testing.T) {
	s := &Sharing{
		SID:    "sharing-id",
		Active: true,
		Owner:  true,
		Members: []Member{
			{Status: MemberStatusOwner},
			{Status: MemberStatusReady, Instance: "https://recipient.example.test"},
		},
		Credentials: nil,
	}

	checks := s.checkSharingCredentials()

	requireCheck(t, checks, "invalid_number_of_credentials", true)
}

func TestCheckSharingCredentialsSharedDriveRecipient(t *testing.T) {
	s := &Sharing{
		SID:    "sharing-id",
		Active: true,
		Owner:  false,
		Drive:  true,
		Members: []Member{
			{Instance: "https://owner.example.test"},
			{Instance: "https://recipient.example.test"},
		},
		Credentials: []Credentials{{}},
	}

	checks := s.checkSharingCredentials()
	requireCheck(t, checks, "missing_access_token", false)

	// With valid DriveToken
	s.Credentials[0].DriveToken = "drive-token"
	checks = s.checkSharingCredentials()
	require.Empty(t, checks)

	// With invalid count
	s.Credentials = nil
	checks = s.checkSharingCredentials()
	requireCheck(t, checks, "invalid_number_of_credentials", false)
}

func requireCheck(t *testing.T, checks []map[string]interface{}, typ string, owner bool) {
	t.Helper()
	for _, c := range checks {
		if c["type"] == typ && c["owner"] == owner {
			return
		}
	}
	require.Failf(t, "missing check", "expected type=%q owner=%t in %#v", typ, owner, checks)
}

func TestFindMemberByState(t *testing.T) {
	s := &Sharing{
		Owner:       true,
		Members:     []Member{{Status: MemberStatusOwner}, {Name: "Bob"}, {Name: "Charlie"}},
		Credentials: []Credentials{{State: "bob"}, {State: "charlie"}},
	}
	member, err := s.FindMemberByState("charlie")
	require.NoError(t, err)
	require.Same(t, &s.Members[2], member)

	_, err = s.FindMemberByState("unknown")
	require.ErrorIs(t, err, ErrMemberNotFound)
	s.Members = s.Members[:2]
	_, err = s.FindMemberByState("charlie")
	require.ErrorIs(t, err, ErrInvalidSharing)
	s.Owner = false
	_, err = s.FindMemberByState("bob")
	require.ErrorIs(t, err, ErrInvalidSharing)
}

func TestFindMemberByInteractCodeWithDuplicatePermissions(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	require.NoError(t, couchdb.ResetDB(inst, consts.Permissions))

	const sharingID = "sharing-duplicate-interact-permissions"
	const aliceEmail = "alice@example.test"
	const bobEmail = "bob@example.test"

	aliceToken := "alice-interact-token"
	bobToken := "bob-interact-token"
	perms := permission.Permission{
		Permissions: permission.Set{{
			Title:  "Shared drive",
			Type:   consts.Files,
			Values: []string{"shared-drive-root"},
			Verbs:  permission.ALL,
		}},
	}

	err := couchdb.CreateDoc(inst, &permission.Permission{
		Type:        permission.TypeShareInteract,
		Permissions: perms.Permissions,
		Codes: map[string]string{
			aliceEmail: aliceToken,
		},
		SourceID: consts.Sharings + "/" + sharingID,
	})
	require.NoError(t, err)
	err = couchdb.CreateDoc(inst, &permission.Permission{
		Type:        permission.TypeShareInteract,
		Permissions: perms.Permissions,
		Codes: map[string]string{
			bobEmail: bobToken,
		},
		SourceID: consts.Sharings + "/" + sharingID,
	})
	require.NoError(t, err)

	targetEmail := bobEmail
	targetToken := bobToken

	s := Sharing{
		SID: sharingID,
		Members: []Member{
			{Email: "owner@example.test", Status: MemberStatusOwner},
			{Email: aliceEmail, Status: MemberStatusReady},
			{Email: bobEmail, Status: MemberStatusReady},
		},
	}
	member, err := s.FindMemberByInteractCode(inst, targetToken)
	require.NoError(t, err)
	require.Equal(t, targetEmail, member.Email)
}

func TestGetInteractCodeConcurrentCalls(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	require.NoError(t, couchdb.ResetDB(inst, consts.Permissions))

	calls := 100
	if os.Getenv("COZY_STRESS_TESTS") == "1" {
		calls = 1000
	}
	sharingID := "sharing-concurrent-interact-permissions"
	s := Sharing{
		SID:     sharingID,
		AppSlug: "drive",
		Rules: []Rule{{
			Title:   "Shared drive",
			DocType: consts.Files,
			Values:  []string{"shared-drive-root"},
		}},
	}

	members := make([]Member, calls)
	codes := make([]string, calls)
	errs := make(chan error, calls)
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(calls)

	for i := 0; i < calls; i++ {
		members[i] = Member{Email: fmt.Sprintf("member-%04d@example.test", i)}
		go func(i int) {
			defer wg.Done()
			<-start
			code, err := s.GetInteractCode(inst, &members[i], i+1)
			if err != nil {
				errs <- err
				return
			}
			codes[i] = code
		}(i)
	}

	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	interact, err := permission.GetForShareInteract(inst, sharingID)
	require.NoError(t, err)
	require.Len(t, interact.Codes, calls)
	for i, member := range members {
		require.NotEmpty(t, codes[i])
		require.Equal(t, codes[i], interact.Codes[member.Email])
	}

	var perms []permission.Permission
	req := couchdb.FindRequest{
		UseIndex: "by-source-and-type",
		Selector: mango.And(
			mango.Equal("type", permission.TypeShareInteract),
			mango.Equal("source_id", consts.Sharings+"/"+sharingID),
		),
		Limit: calls,
	}
	require.NoError(t, couchdb.FindDocs(inst, consts.Permissions, &req, &perms))
	require.Len(t, perms, 1)
	require.Equal(t, permission.ShareInteractPermissionID(sharingID), perms[0].ID())
}

func TestMemberFor(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()

	t.Run("Owner", func(t *testing.T) {
		s := &Sharing{
			Owner: true,
			Members: []Member{
				{Status: MemberStatusOwner, Name: "Alice", Email: "alice@cozy.tools"},
			},
		}
		m := s.MemberFor(inst)
		if assert.NotNil(t, m) {
			assert.Equal(t, MemberStatusOwner, m.Status)
		}
	})

	t.Run("OwnerNoMembers", func(t *testing.T) {
		s := &Sharing{Owner: true}
		assert.Nil(t, s.MemberFor(inst))
	})

	t.Run("RecipientByDomain", func(t *testing.T) {
		s := &Sharing{
			Owner: false,
			Members: []Member{
				{Status: MemberStatusOwner, Instance: "https://owner.cozy.tools"},
				{Status: MemberStatusReady, Instance: "https://" + inst.Domain, ReadOnly: true},
			},
		}
		m := s.MemberFor(inst)
		if assert.NotNil(t, m) {
			assert.True(t, m.ReadOnly)
		}
	})

	t.Run("NotAMember", func(t *testing.T) {
		s := &Sharing{
			Owner: false,
			Members: []Member{
				{Status: MemberStatusOwner, Instance: "https://owner.cozy.tools"},
				{Status: MemberStatusReady, Instance: "https://charlie.cozy.tools"},
			},
		}
		assert.Nil(t, s.MemberFor(inst))
	})

	t.Run("RevokedMemberSkipped", func(t *testing.T) {
		s := &Sharing{
			Owner: false,
			Members: []Member{
				{Status: MemberStatusOwner, Instance: "https://owner.cozy.tools"},
				{Status: MemberStatusRevoked, Instance: "https://" + inst.Domain, ReadOnly: false},
			},
		}
		assert.Nil(t, s.MemberFor(inst))
	})
}

func TestMemberMatching(t *testing.T) {
	s := &Sharing{Members: []Member{
		{Status: MemberStatusOwner, Name: "Alice", Email: "alice@example.net", Instance: "https://alice.example.net"},
		{Status: MemberStatusReady, Name: "Dave", Email: "dave@example.net", Instance: "https://dave.example.net"},
		{Status: MemberStatusRevoked, Name: "Eve", Email: "eve@example.net", Instance: "https://eve.example.net"},
		{Status: MemberStatusSeen, Name: "Frank", Email: "frank@example.net", Instance: "https://frank.example.net"},
	}}

	byEmail := s.MemberMatching(&Member{Email: "dave@example.net"})
	require.NotNil(t, byEmail)
	assert.Equal(t, "Dave", byEmail.Name)

	byInstance := s.MemberMatching(&Member{Instance: "https://dave.example.net"})
	require.NotNil(t, byInstance)
	assert.Equal(t, "dave@example.net", byInstance.Email)

	assert.Nil(t, s.MemberMatching(&Member{Email: "eve@example.net"}), "revoked members must not match")
	assert.Nil(t, s.MemberMatching(&Member{Email: "frank@example.net"}), "members who have not accepted the sharing must not match")
	assert.Nil(t, s.MemberMatching(&Member{Email: "alice@example.net"}), "the owner entry must not match")
	assert.Nil(t, s.MemberMatching(&Member{Instance: "https://alice.example.net"}), "the owner entry must not match")
	assert.Nil(t, s.MemberMatching(&Member{Email: "stranger@example.net"}))
	assert.Nil(t, s.MemberMatching(nil))
	assert.Nil(t, s.MemberMatching(&Member{}))
}

func TestAddMemberMatchesEmailsCaseInsensitively(t *testing.T) {
	config.UseTestFile(t)
	newSharing := func(status string) *Sharing {
		return &Sharing{
			Members: []Member{
				{Status: MemberStatusOwner, Email: "alice@example.net"},
				{Status: status, Email: "Bob@Example.net"},
			},
			Credentials: []Credentials{{State: "old"}},
		}
	}
	bob := Member{Status: MemberStatusMailNotSent, Name: "Bob", Email: "bob@example.net", OnlyInGroups: true}

	t.Run("Ready", func(t *testing.T) {
		s := newSharing(MemberStatusReady)
		state, idx, err := s.addMember(&instance.Instance{}, bob)
		require.NoError(t, err)
		assert.Empty(t, state)
		assert.Equal(t, 1, idx)
		assert.Len(t, s.Members, 2, "the same person is not added twice")
	})

	t.Run("Pending", func(t *testing.T) {
		s := newSharing(MemberStatusPendingInvitation)
		state, idx, err := s.addMember(&instance.Instance{}, bob)
		require.NoError(t, err)
		assert.Equal(t, 1, idx)
		require.Len(t, s.Members, 2, "the same person is not added twice")
		assert.Equal(t, Member{Status: MemberStatusMailNotSent, Name: "Bob", Email: "Bob@Example.net"}, s.Members[1],
			"a direct member stays direct")
		require.Len(t, s.Credentials, 1)
		assert.Equal(t, state, s.Credentials[0].State)
	})
}

func TestSendDelegatedMatchesEmailsCaseInsensitively(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()

	// safehttp blocks loopback addresses outside dev mode; enable it so the
	// in-memory httptest server is reachable.
	oldBuildMode := build.BuildMode
	build.BuildMode = build.ModeDev
	t.Cleanup(func() { build.BuildMode = oldBuildMode })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"charlie@example.net": "state"}`))
	}))
	defer srv.Close()

	now := time.Now()
	s := &Sharing{
		Active: true,
		Members: []Member{
			{Status: MemberStatusOwner, Instance: srv.URL},
			{Status: MemberStatusReady, Instance: "https://" + inst.Domain},
			{Status: MemberStatusReady, Email: "Bob@Example.net"},
			{Status: MemberStatusPendingInvitation, Email: "Charlie@Example.net"},
		},
		Credentials: []Credentials{{
			AccessToken: &auth.AccessToken{AccessToken: "test-token"},
		}},
		Rules:     []Rule{{Title: "Test", DocType: "io.cozy.tests", Values: []string{uuidv7()}}},
		CreatedAt: now,
		UpdatedAt: now,
	}
	require.NoError(t, couchdb.CreateDoc(inst, s))

	api := &APIDelegateAddContacts{members: []Member{
		{Status: MemberStatusMailNotSent, Email: "bob@example.net"},
		{Status: MemberStatusMailNotSent, Email: "charlie@example.net"},
	}}
	require.NoError(t, s.SendDelegated(inst, api))

	require.Len(t, s.Members, 4, "the same person is not added twice")
	assert.Equal(t, MemberStatusReady, s.Members[2].Status)
	assert.Equal(t, MemberStatusPendingInvitation, s.Members[3].Status)
}

func TestFindOrgInstance(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	orgID := "fe" + suffix
	newInstance := func(domain, orgID string) *instance.Instance {
		inst, err := lifecycle.Create(&lifecycle.Options{Domain: domain, OrgID: orgID})
		require.NoError(t, err)
		t.Cleanup(func() { _ = lifecycle.Destroy(inst.Domain) })
		return inst
	}
	org := newInstance(orgID+".fe.localhost", orgID)
	alice := newInstance("alice-"+suffix+".fe.localhost", orgID)
	// Not next to the org instance: found by listing the organization.
	bob := newInstance("bob-"+suffix+".other.localhost", orgID)
	lone := newInstance("lone-"+suffix+".fe.localhost", "lone"+suffix)

	for _, inst := range []*instance.Instance{org, alice, bob} {
		found, err := findOrgInstance(inst)
		require.NoError(t, err)
		require.NotNil(t, found, inst.Domain)
		assert.Equal(t, org.Domain, found.Domain)
	}
	found, err := findOrgInstance(lone)
	require.NoError(t, err)
	assert.Nil(t, found)
}

func TestFindContactByEmail(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	orgID := "fe" + suffix
	orgDomain := "acme-" + suffix + ".example"
	newInstance := func(domain string) *instance.Instance {
		inst, err := lifecycle.Create(&lifecycle.Options{Domain: domain, OrgDomain: orgDomain, OrgID: orgID})
		require.NoError(t, err)
		t.Cleanup(func() { _ = lifecycle.Destroy(inst.Domain) })
		return inst
	}
	org := newInstance(orgID + ".fe.localhost")
	alice := newInstance("alice-" + suffix + ".fe.localhost")

	bob, err := contact.Create(org, contact.CreateOptions{Email: "Bob@Acme.example", CozyURL: "https://bob.acme.example"})
	require.NoError(t, err)
	carol, err := contact.Create(alice, contact.CreateOptions{Email: "carol@friends.example"})
	require.NoError(t, err)

	legacyView := *couchdb.ContactByEmail
	legacyView.Map = `function(doc) {
		if (isArray(doc.email)) {
			for (var i = 0; i < doc.email.length; i++) emit(doc.email[i].address, doc._id);
		}
	}`
	require.NoError(t, couchdb.DefineView(org, &legacyView))
	org.IndexViewsVersion = couchdb.IndexViewsVersion - 1
	require.NoError(t, instance.Update(org))

	c, created, err := FindContactByEmail(alice, "bob@acme.example")
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, bob.ID(), c.ID())
	assert.Equal(t, "https://bob.acme.example", c.PrimaryCozyURL())
	var legacyResult couchdb.ViewResponse
	require.NoError(t, couchdb.ExecView(org, couchdb.ContactByEmail, &couchdb.ViewRequest{Key: "Bob@Acme.example"}, &legacyResult))
	require.Len(t, legacyResult.Rows, 1, "older stacks can still query the original address during rollout")
	_, err = contact.FindByEmail(alice, "bob@acme.example")
	assert.ErrorIs(t, err, contact.ErrNotFound)

	c, created, err = FindContactByEmail(alice, "carol@friends.example")
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, carol.ID(), c.ID())

	c, created, err = FindContactByEmail(alice, "dave@unknown.example")
	require.NoError(t, err)
	assert.True(t, created)
	saved, err := contact.FindExternalWithoutCardDAVPath(alice, "dave@unknown.example")
	require.NoError(t, err, "the common feed must be able to take the created contact over")
	assert.Equal(t, c.ID(), saved.ID())

	_, _, err = FindContactByEmail(alice, "dup")
	assert.ErrorIs(t, err, ErrInvalidEmail)
	_, _, err = FindContactByEmail(alice, "Bob <bob@acme.example>")
	assert.ErrorIs(t, err, ErrInvalidEmail)
	_, err = contact.FindByEmail(alice, "dup")
	assert.ErrorIs(t, err, contact.ErrNotFound)

	// AddEmail returns the email only when it created the contact.
	s := &Sharing{Members: []Member{{Status: MemberStatusOwner}}}
	collected, err := s.AddEmail(alice, "frank@unknown.example", false)
	require.NoError(t, err)
	assert.Equal(t, "frank@unknown.example", collected)
	collected, err = s.AddEmail(alice, "carol@friends.example", false)
	require.NoError(t, err)
	assert.Empty(t, collected)

	// MembersFromEmails resolves the emails and lists the contacts it created.
	members, newContacts, err := MembersFromEmails(alice, []string{"bob@acme.example", "gina@unknown.example"}, true)
	require.NoError(t, err)
	require.Len(t, members, 2)
	assert.Equal(t, "https://bob.acme.example", members[0].Instance)
	assert.True(t, members[0].ReadOnly)
	assert.Equal(t, "gina@unknown.example", members[1].Email)
	assert.Equal(t, []string{"gina@unknown.example"}, newContacts)

	// A contact created before a failure is still listed.
	_, newContacts, err = MembersFromEmails(alice, []string{"hank@unknown.example", "dup"}, false)
	assert.ErrorIs(t, err, ErrInvalidEmail)
	assert.Equal(t, []string{"hank@unknown.example"}, newContacts)

	full := &Sharing{Members: make([]Member, MaxMembersPerSharing(alice))}
	collected, err = full.AddEmail(alice, "erin@unknown.example", false)
	assert.ErrorIs(t, err, ErrTooManyMembers)
	assert.Empty(t, collected)
	_, err = contact.FindByEmail(alice, "erin@unknown.example")
	assert.ErrorIs(t, err, contact.ErrNotFound, "the contact created for a failed add must be removed")
}

type fakePublisher struct {
	requests []messaging.PublishRequest
	err      error
}

func (f *fakePublisher) Publish(_ context.Context, req messaging.PublishRequest) error {
	f.requests = append(f.requests, req)
	return f.err
}

func TestPublishCollectedContacts(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)

	config.GetConfig().Contexts = map[string]interface{}{
		"collected-on": map[string]interface{}{"common_contacts": true},
	}
	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	newInstance := func(name, contextName, email string) *instance.Instance {
		inst, err := lifecycle.Create(&lifecycle.Options{Domain: name + "-" + suffix + ".fe.localhost", ContextName: contextName})
		require.NoError(t, err)
		t.Cleanup(func() { _ = lifecycle.Destroy(inst.Domain) })
		if email != "" {
			require.NoError(t, instance.SetEmail(inst, email))
		}
		return inst
	}

	alice := newInstance("alice", "collected-on", "alice-"+suffix+"@acme.example")
	ctx := context.Background()
	address := func(card map[string]interface{}) interface{} {
		return card["emails"].(map[string]interface{})["e1"].(map[string]interface{})["address"]
	}
	// The contacts created by a request go in a single message.
	fake := &fakePublisher{}
	require.NoError(t, PublishCollectedContacts(ctx, alice, fake, CollectedContactsMsg{Emails: []string{"dave@unknown.example", "erin@unknown.example"}}))
	require.Len(t, fake.requests, 1)
	req := fake.requests[0]
	assert.Equal(t, alice.ContextName, req.ContextName)
	assert.Equal(t, rabbitmq.ExchangeContactsCollected, req.Exchange)
	assert.True(t, req.Fanout)
	assert.Empty(t, req.RoutingKey)
	msg := req.Payload.(rabbitmq.CollectedContactsMessage)
	assert.Equal(t, alice.Email, msg.UserEmail)
	require.Len(t, msg.CollectedContacts, 2)
	assert.Equal(t, "dave@unknown.example", address(msg.CollectedContacts[0]))
	assert.Equal(t, "erin@unknown.example", address(msg.CollectedContacts[1]))
	assert.NotContains(t, msg.CollectedContacts[0], "name")

	// A full contact carries every field the feed writes back, so the round
	// trip through Sabre loses nothing.
	full := &fakePublisher{}
	require.NoError(t, PublishCollectedContacts(ctx, alice, full, CollectedContactsMsg{
		Contacts: []CollectedContact{
			{Name: "Bob Martin", GivenName: "Bob", FamilyName: "Martin", Emails: []string{"dave@unknown.example", "[REDACTED-EMAIL-f2c9bdb2]"}, Phones: []string{"+33600000000"}},
			{Emails: []string{"erin@unknown.example"}},
		},
	}))
	require.Len(t, full.requests, 1)
	cards := full.requests[0].Payload.(rabbitmq.CollectedContactsMessage).CollectedContacts
	require.Len(t, cards, 2)
	assert.Equal(t, map[string]interface{}{
		"@type": "Card",
		"name": map[string]interface{}{"@type": "Name", "full": "Bob Martin", "components": []interface{}{
			map[string]interface{}{"kind": "given", "value": "Bob"},
			map[string]interface{}{"kind": "surname", "value": "Martin"},
		}},
		"emails": map[string]interface{}{
			"e1": map[string]interface{}{"address": "dave@unknown.example", "pref": 1},
			"e2": map[string]interface{}{"address": "[REDACTED-EMAIL-f2c9bdb2]"},
		},
		"phones": map[string]interface{}{
			"p1": map[string]interface{}{"number": "+33600000000", "pref": 1},
		},
	}, cards[0])
	assert.Equal(t, map[string]interface{}{
		"@type":  "Card",
		"emails": map[string]interface{}{"e1": map[string]interface{}{"address": "erin@unknown.example", "pref": 1}},
	}, cards[1])

	// A publish error is returned, so the job can retry.
	failing := &fakePublisher{err: errors.New("broker down")}
	err := PublishCollectedContacts(ctx, alice, failing, CollectedContactsMsg{Emails: []string{"dave@unknown.example"}})
	assert.ErrorIs(t, err, failing.err)
	err = PublishCollectedContacts(ctx, alice, nil, CollectedContactsMsg{Emails: []string{"dave@unknown.example"}})
	assert.ErrorIs(t, err, errNoCollectedPublisher)

	// Nothing is published without contacts, common contacts or an email.
	silent := &fakePublisher{}
	require.NoError(t, PublishCollectedContacts(ctx, alice, silent, CollectedContactsMsg{}))
	standalone := newInstance("bob", "", "bob-"+suffix+"@acme.example")
	require.NoError(t, PublishCollectedContacts(ctx, standalone, silent, CollectedContactsMsg{Emails: []string{"erin@unknown.example"}}))
	noEmail := newInstance("carol", "collected-on", "")
	require.NoError(t, PublishCollectedContacts(ctx, noEmail, silent, CollectedContactsMsg{Emails: []string{"erin@unknown.example"}}))
	assert.Empty(t, silent.requests)
}

// A member who answers while another member is added: the answer must not
// make the stack lose the added member, whose own answer would then get a 404.
func TestAddGroupsAndContactsKeepsMemberAddedDuringAnswer(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()

	s := createDriveSharingForGroupTest(t, inst, "Concurrent answer")
	bob := createContactInGroups(t, inst, "ConcurrentBob", nil)
	carol := createContactInGroups(t, inst, "ConcurrentCarol", nil)
	require.NoError(t, s.AddGroupsAndContacts(inst, nil, []string{bob.ID()}, nil, false))

	// Bob answers while s is still the revision before his answer
	answered := &Sharing{}
	require.NoError(t, couchdb.GetDoc(inst, consts.Sharings, s.SID, answered))
	answered.Members[1].Status = MemberStatusReady
	answered.Credentials[0].InboundClientID = "bob-client"
	require.NoError(t, couchdb.UpdateDoc(inst, answered))

	require.NoError(t, s.AddGroupsAndContacts(inst, nil, []string{carol.ID()}, nil, false))

	stored := &Sharing{}
	require.NoError(t, couchdb.GetDoc(inst, consts.Sharings, s.SID, stored))
	require.Len(t, stored.Members, 3)
	assert.Equal(t, MemberStatusReady, stored.Members[1].Status)
	assert.Equal(t, "bob-client", stored.Credentials[0].InboundClientID)
	assert.Equal(t, "concurrentcarol@cozy.tools", stored.Members[2].Email)
	require.Len(t, stored.Credentials, 2)
	assert.Equal(t, []string{stored.Credentials[1].State}, invitationStates(t, inst, "concurrentcarol@cozy.tools"))
}

func TestAddAndInviteMembersGivesUpAfterConflicts(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()

	s := createDriveSharingForGroupTest(t, inst, "Conflicting adds")
	dave := createContactInGroups(t, inst, "ConflictingDave", nil)
	calls := 0
	err := s.addAndInviteMembers(inst, func() error {
		calls++
		concurrent := &Sharing{}
		require.NoError(t, couchdb.GetDoc(inst, consts.Sharings, s.SID, concurrent))
		concurrent.Description = fmt.Sprintf("Changed %d", calls)
		require.NoError(t, couchdb.UpdateDoc(inst, concurrent))
		return s.AddContact(inst, dave.ID(), false)
	})

	assert.True(t, couchdb.IsConflictError(err), "%v", err)
	assert.Equal(t, 4, calls)
	stored := &Sharing{}
	require.NoError(t, couchdb.GetDoc(inst, consts.Sharings, s.SID, stored))
	assert.Len(t, stored.Members, 1)
	assert.Empty(t, invitationStates(t, inst, "conflictingdave@cozy.tools"))
}

func TestSendInvitationsSkipsMailWhenShortcutAlreadyAccepted(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()

	// safehttp blocks loopback addresses outside dev mode
	oldBuildMode := build.BuildMode
	build.BuildMode = build.ModeDev
	t.Cleanup(func() { build.BuildMode = oldBuildMode })

	puts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			puts++
		}
		w.WriteHeader(http.StatusConflict)
	}))
	defer srv.Close()

	s := createDriveSharingForGroupTest(t, inst, "Accepted meanwhile")
	s.Members = append(s.Members, Member{
		Status: MemberStatusMailNotSent, Email: "accepted@cozy.tools", Instance: srv.URL,
	})
	s.Credentials = append(s.Credentials, Credentials{State: "accepted-state", XorKey: MakeXorKey()})
	require.NoError(t, couchdb.UpdateDoc(inst, s))

	require.NoError(t, s.SendInvitations(inst, nil))
	assert.Equal(t, 1, puts)
	assert.Empty(t, invitationStates(t, inst, "accepted@cozy.tools"))
	stored, err := FindSharing(inst, s.SID)
	require.NoError(t, err)
	assert.Equal(t, MemberStatusPendingInvitation, stored.Members[1].Status)
}

func TestSendInvitationsWritesTheDriveCodesOnce(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()

	// safehttp blocks loopback addresses outside dev mode
	oldBuildMode := build.BuildMode
	build.BuildMode = build.ModeDev
	t.Cleanup(func() { build.BuildMode = oldBuildMode })

	// Each recipient gets its token and invitation state in the request.
	var mu sync.Mutex
	tokens := make(map[string]string)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req Sharing
		if _, err := jsonapi.Bind(r.Body, &req); err != nil || len(req.Credentials) != 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		tokens[req.Credentials[0].State] += req.Credentials[0].DriveToken
	}))
	defer srv.Close()

	// The first member has no email, and all share the same URL.
	const n = 20
	email := func(i int) string {
		if i == 0 {
			return ""
		}
		return fmt.Sprintf("member%d@cozy.tools", i)
	}
	s := createDriveSharingForGroupTest(t, inst, "Many members")
	for i := range n {
		s.Members = append(s.Members, Member{Status: MemberStatusMailNotSent, Email: email(i), Instance: srv.URL})
		s.Credentials = append(s.Credentials, Credentials{State: fmt.Sprintf("state%d", i), XorKey: MakeXorKey()})
	}
	require.NoError(t, couchdb.UpdateDoc(inst, s))

	require.NoError(t, s.SendInvitations(inst, nil))
	srv.Close() // waits for the handlers
	interact, err := permission.GetForShareInteract(inst, s.SID)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(interact.Rev(), "1-"), "one write for all the codes, got %s", interact.Rev())
	stored, err := FindSharing(inst, s.SID)
	require.NoError(t, err)
	assert.Len(t, tokens, n)
	sent := make(map[string]bool)
	for i := range n {
		code := interact.Codes[cmp.Or(email(i), srv.URL)]
		assert.NotEmpty(t, code)
		assert.Equal(t, code, tokens[fmt.Sprintf("state%d", i)], "one request with the member's own token")
		sent[code] = true
		if i > 0 {
			assert.Empty(t, invitationStates(t, inst, email(i)))
		}
		assert.Equal(t, MemberStatusPendingInvitation, stored.Members[i+1].Status)
	}
	assert.Len(t, sent, n, "no two members share a token")
}

func TestSendShortcutWithItsTokenCreatesNoCode(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()

	// safehttp blocks loopback addresses outside dev mode
	oldBuildMode := build.BuildMode
	build.BuildMode = build.ModeDev
	t.Cleanup(func() { build.BuildMode = oldBuildMode })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()

	s := createDriveSharingForGroupTest(t, inst, "Revoked before its shortcut")
	s.Members = append(s.Members, Member{Status: MemberStatusMailNotSent, Email: "bob@cozy.tools", Instance: srv.URL})
	s.Credentials = append(s.Credentials, Credentials{State: "state", XorKey: MakeXorKey()})
	require.NoError(t, couchdb.UpdateDoc(inst, s))
	codes, err := s.createInteractCodes(inst, []int{1})
	require.NoError(t, err)
	token := s.interactCodeOf(codes, &s.Members[1], 1)
	require.NotEmpty(t, token)

	// The owner revokes the member before its shortcut goes out.
	require.NoError(t, s.RemoveInteractPermissionsForAMember(inst, &s.Members[1], 1))
	require.NoError(t, s.Members[1].SendShortcut(inst, s, "", token))
	interact, err := permission.GetForShareInteract(inst, s.SID)
	require.NoError(t, err)
	assert.Empty(t, s.interactCodeOf(interact.Codes, &s.Members[1], 1))
}

func TestUpdateMemberStatusesKeepsAChangeMadeMeanwhile(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()

	for name, tc := range map[string]struct {
		change func(s *Sharing)
		want   string
	}{
		"revoked": {func(s *Sharing) {
			s.Members[1].Status = MemberStatusRevoked
			s.Credentials[0] = Credentials{}
		}, MemberStatusRevoked},
		"invited again": {func(s *Sharing) { s.Credentials[0].State = "new-state" }, MemberStatusMailNotSent},
		"seen":          {func(s *Sharing) { s.Members[1].Status = MemberStatusSeen }, MemberStatusSeen},
		"other change":  {func(s *Sharing) { s.Description = "renamed" }, MemberStatusPendingInvitation},
	} {
		t.Run(name, func(t *testing.T) {
			s := createDriveSharingForGroupTest(t, inst, name)
			s.Members = append(s.Members, Member{Status: MemberStatusMailNotSent, Email: "bob@cozy.tools"})
			s.Credentials = append(s.Credentials, Credentials{State: "state"})
			require.NoError(t, couchdb.UpdateDoc(inst, s))
			other, err := FindSharing(inst, s.SID)
			require.NoError(t, err)
			tc.change(other)
			require.NoError(t, couchdb.UpdateDoc(inst, other))

			s.Members[1].Status = MemberStatusPendingInvitation
			require.NoError(t, s.updateMemberStatusesWithRetry(inst, []string{"", MemberStatusPendingInvitation}))
			stored, err := FindSharing(inst, s.SID)
			require.NoError(t, err)
			assert.Equal(t, tc.want, stored.Members[1].Status)
		})
	}
}

func TestUpdateMemberStatusesWaitsForTheAnswers(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	s := &Sharing{
		Owner:       true,
		Members:     []Member{{Status: MemberStatusOwner}, {Status: MemberStatusMailNotSent, Email: "bob@example.net"}},
		Credentials: []Credentials{{State: "state"}},
	}
	require.NoError(t, couchdb.CreateDoc(inst, s))
	invited, err := FindSharing(inst, s.SID)
	require.NoError(t, err)

	mu := s.ownerAnswersLock(inst)
	require.NoError(t, mu.Lock())
	release := sync.OnceFunc(mu.Unlock)
	defer release()
	done := make(chan error, 1)
	go func() {
		done <- invited.updateMemberStatusesWithRetry(inst, []string{"", MemberStatusPendingInvitation})
	}()
	// More writes than the save has retries, while the answers hold the lock.
	// A conflict only means that the save did not wait, which is checked below.
	for k := range 5 {
		latest, err := FindSharing(inst, s.SID)
		require.NoError(t, err)
		latest.Description = fmt.Sprintf("answer %d", k)
		if err := couchdb.UpdateDoc(inst, latest); !couchdb.IsConflictError(err) {
			require.NoError(t, err)
		}
	}
	// A save slower than this passes without the lock, never fails with it.
	select {
	case err := <-done:
		require.Fail(t, "the statuses were saved without waiting for the answers", "error: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	release()

	require.NoError(t, <-done)
	found, err := FindSharing(inst, s.SID)
	require.NoError(t, err)
	require.Equal(t, MemberStatusPendingInvitation, found.Members[1].Status)
}

func TestSendInvitationsMailLimits(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()

	invite := func(email string) error {
		s := createDriveSharingForGroupTest(t, inst, email)
		s.Members = append(s.Members, Member{Status: MemberStatusMailNotSent, Email: email})
		s.Credentials = append(s.Credentials, Credentials{State: email, XorKey: MakeXorKey()})
		require.NoError(t, couchdb.UpdateDoc(inst, s))
		return s.SendInvitations(inst, nil)
	}
	setLimit := func(ct limits.CounterType, limit int64) {
		old := limits.GetMaximumLimit(ct)
		limits.SetMaximumLimit(ct, limit)
		t.Cleanup(func() { limits.SetMaximumLimit(ct, old) })
	}

	setLimit(limits.JobSendMailType, 0)
	require.NoError(t, invite("past-mail-limit@cozy.tools"))
	assert.Len(t, invitationStates(t, inst, "past-mail-limit@cozy.tools"), 1)

	setLimit(limits.SharingInviteType, 0)
	assert.ErrorIs(t, invite("past-invite-limit@cozy.tools"), ErrInvitationNotSent)
	assert.Empty(t, invitationStates(t, inst, "past-invite-limit@cozy.tools"))
}

func TestShortcutErrorTextHidesTheInvitationLink(t *testing.T) {
	netErr := &url.Error{Op: "Put", URL: "https://bob.cozy.tools/sharings/1?state=secret", Err: errors.New("connection refused")}
	assert.Equal(t, "connection refused", shortcutErrorText(netErr))
	answer := &request.Error{Status: "Bad Request", Title: "Bad Request", Detail: "state=secret"}
	assert.Equal(t, "Bad Request", shortcutErrorText(answer))
}

// invitationStates returns the states in the links of the sharing invitations
// mailed to email.
func invitationStates(t *testing.T, inst *instance.Instance, email string) []string {
	t.Helper()
	var jobs []job.Job
	err := couchdb.GetAllDocs(inst, consts.Jobs, &couchdb.AllDocsRequest{}, &jobs)
	if couchdb.IsNoDatabaseError(err) {
		return nil
	}
	require.NoError(t, err)
	var states []string
	for _, j := range jobs {
		var opts mail.Options
		if j.WorkerType != "sendmail" || json.Unmarshal(j.Message, &opts) != nil ||
			opts.TemplateName != "sharing_request" || len(opts.To) == 0 || opts.To[0].Email != email {
			continue
		}
		link, _ := opts.TemplateValues["SharingLink"].(string)
		u, err := url.Parse(link)
		require.NoError(t, err)
		states = append(states, u.Query().Get("state"))
	}
	return states
}
