package sharing

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"github.com/cozy/cozy-stack/client/request"
	"github.com/cozy/cozy-stack/model/instance"
	build "github.com/cozy/cozy-stack/pkg/config"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/stretchr/testify/require"
)

func TestShouldRefreshToken(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   bool
	}{
		{http.StatusBadRequest, true},
		{http.StatusUnauthorized, true},
		{http.StatusGone, true},
		{http.StatusForbidden, false},
		{http.StatusNotFound, false},
		{http.StatusConflict, false},
		{http.StatusUnprocessableEntity, false},
		{http.StatusInternalServerError, false},
	} {
		require.Equal(t, tc.want, ShouldRefreshToken(tc.status), "unexpected result for status %d", tc.status)
	}
}

func TestDiscoveryWhileAnotherMemberFinishesSetup(t *testing.T) {
	owner := setupMembersRound(t)
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	for _, tc := range []struct {
		name         string
		instance     string
		batchPending bool
		change       func(*Sharing)
	}{
		{name: "new address"},
		{name: "known address", instance: srv.URL},
		{name: "batch pending", instance: srv.URL, batchPending: true},
		{name: "revoked", change: func(s *Sharing) { s.Members[2].Status = MemberStatusRevoked }},
		{name: "accepted", change: func(s *Sharing) { s.Members[2].Status = MemberStatusReady }},
		{name: "reinvited", change: func(s *Sharing) { s.Credentials[1].State = "replacement" }},
		{name: "address changed", change: func(s *Sharing) { s.Members[2].Instance = "https://other.example" }},
		{name: "rights changed", change: func(s *Sharing) { s.Members[2].ReadOnly = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Sharing{
				Owner: true, Active: true,
				Members: []Member{
					{Status: MemberStatusOwner, Instance: owner.PageURL("", nil)},
					{Status: MemberStatusReady, Instance: "https://bob.example"},
					{Status: MemberStatusPendingInvitation, Email: "charlie@example.net", Instance: tc.instance},
				},
				Credentials: []Credentials{
					{State: "bob"},
					{State: "charlie", XorKey: MakeXorKey(), BatchPending: tc.batchPending},
				},
			}
			require.NoError(t, couchdb.CreateDoc(owner, s))
			// Bob's setup saves a trigger after discovery loaded Charlie's invitation.
			updated := s.Clone().(*Sharing)
			updated.Triggers.UploadID = "upload"
			if tc.change != nil {
				tc.change(updated)
			}
			require.NoError(t, couchdb.UpdateDoc(owner, updated))

			before := requests.Load()
			member := &s.Members[2]
			err := s.RegisterCozyURLInteractive(owner, member, srv.URL)
			require.Equal(t, before+1, requests.Load(), "send the invitation only once")
			saved, readErr := FindSharing(owner, s.SID)
			require.NoError(t, readErr)
			require.Equal(t, "upload", saved.Triggers.UploadID)
			if tc.change != nil {
				require.ErrorIs(t, err, ErrInvalidSharing)
				require.Equal(t, updated.SRev, saved.SRev, "leave the changed invitation alone")
				return
			}
			require.NoError(t, err)
			require.Equal(t, srv.URL, saved.Members[2].Instance)
			require.False(t, saved.Credentials[1].BatchPending)
			if tc.instance == srv.URL && !tc.batchPending {
				require.Equal(t, updated.SRev, saved.SRev, "no extra write for a known address")
			}
			redirect, err := member.GenerateOAuthURL(s, "")
			require.NoError(t, err)
			require.Contains(t, redirect, "state=charlie")
		})
	}
}

func TestRefreshTokenKeepsTheAddressOfADriveMember(t *testing.T) {
	// The Cozy of the member answers with a redirect to another host, or says
	// that it has moved there: the owner of a drive doesn't believe it.
	s := &Sharing{Drive: true, Owner: true}
	redirected := &http.Response{
		StatusCode: http.StatusUnauthorized,
		Request:    &http.Request{URL: &url.URL{Scheme: "https", Host: "alice.example.net"}},
	}
	gone := &request.Error{Status: http.StatusText(http.StatusGone), Title: "https://alice.example.net"}
	for name, answer := range map[string]struct {
		res *http.Response
		err error
	}{"redirect": {res: redirected}, "gone": {err: gone}} {
		m := &Member{Instance: "https://betty.example.net"}
		opts := &request.Options{Domain: "betty.example.net", Headers: request.Headers{}}
		_, err := RefreshToken(nil, answer.res, answer.err, s, m, &Credentials{}, opts, nil)
		require.ErrorIs(t, err, ErrNoOAuthClient, name)
		require.Equal(t, "https://betty.example.net", m.Instance, name)
		require.Equal(t, "betty.example.net", opts.Domain, name)
	}
}

func TestCreateSharingRequestPropagatesAccessMode(t *testing.T) {
	config.UseTestFile(t)
	inst := &instance.Instance{Domain: "alice.example.net"}

	// safehttp blocks loopback addresses outside dev mode; enable it so the
	// in-memory httptest server is reachable.
	oldBuildMode := build.BuildMode
	build.BuildMode = build.ModeDev
	t.Cleanup(func() { build.BuildMode = oldBuildMode })

	newSharing := func(accessMode string) *Sharing {
		return &Sharing{
			SID:        "sharing-access-mode-test-" + accessMode,
			AppSlug:    "testapp",
			AccessMode: accessMode,
			Rules: []Rule{{
				Title:   "contacts",
				DocType: consts.Contacts,
				Values:  []string{"io.cozy.contacts"},
			}},
			Members:     []Member{{Email: "bob@example.net", Instance: "recipient"}},
			Credentials: []Credentials{{XorKey: []byte{0x01, 0x02}, State: "state-" + accessMode}},
		}
	}

	startCaptureServer := func() (*httptest.Server, chan []byte) {
		bodyCh := make(chan []byte, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			bodyCh <- b
			w.WriteHeader(http.StatusOK)
		}))
		return srv, bodyCh
	}

	extractAttrs := func(t *testing.T, raw []byte) map[string]interface{} {
		t.Helper()
		var body map[string]interface{}
		require.NoError(t, json.Unmarshal(raw, &body))
		data, ok := body["data"].(map[string]interface{})
		require.True(t, ok, "missing data envelope")
		attrs, ok := data["attributes"].(map[string]interface{})
		require.True(t, ok, "missing data.attributes")
		return attrs
	}

	t.Run("limited_access is propagated to recipient", func(t *testing.T) {
		srv, bodyCh := startCaptureServer()
		defer srv.Close()
		u, err := url.Parse(srv.URL)
		require.NoError(t, err)

		s := newSharing(AccessModeLimitedAccess)
		require.NoError(t, (&s.Members[0]).CreateSharingRequest(inst, s, &s.Credentials[0], u, ""))

		attrs := extractAttrs(t, <-bodyCh)
		require.Equal(t, AccessModeLimitedAccess, attrs["access_mode"])
	})

	t.Run("empty access mode is omitted on the wire", func(t *testing.T) {
		srv, bodyCh := startCaptureServer()
		defer srv.Close()
		u, err := url.Parse(srv.URL)
		require.NoError(t, err)

		s := newSharing("")
		require.NoError(t, (&s.Members[0]).CreateSharingRequest(inst, s, &s.Credentials[0], u, ""))

		attrs := extractAttrs(t, <-bodyCh)
		_, present := attrs["access_mode"]
		require.False(t, present, "access_mode should be omitted when empty (default additive)")
	})
}
