package pointer

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/stretchr/testify/require"
)

type describeTransport func(*http.Request) (*http.Response, error)

func (f describeTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestReadOwnedDriveState(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("COZY_COUCHDB_URL", "http://couch.invalid:5984/")
	config.UseTestFile(t)
	couch := config.CouchClient()
	transport := couch.Transport
	t.Cleanup(func() { couch.Transport = transport })

	const drive = `{"_id":"project","drive":true,"owner":true,"description":"Project",
		"rules":[{"doctype":"io.cozy.files","local":true,"values":["ignored"]},
			{"doctype":"io.cozy.files","values":["root"]}],
		"members":[{"instance":"https://owner.example.test","status":"owner"},
			{"status":"pending"},
			{"email":"invited@example.test","read_only":true,"status":"pending"},
			{"status":"pending"},
			{"instance":"https://former.example.test","status":"revoked"},
			{"status":"pending"}]}`
	requests := []string{}
	couch.Transport = describeTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet || req.URL.Host != "couch.invalid:5984" {
			return nil, fmt.Errorf("unexpected CouchDB request: %s %s", req.Method, req.URL)
		}
		requestPath := req.URL.Path
		requests = append(requests, requestPath)
		status, body := http.StatusOK, ""
		switch requestPath {
		case "/fixture-owner/io-cozy-sharings/project", "/fixture-org/io-cozy-sharings/project":
			body = drive
		case "/fixture-org/io-cozy-sharings/empty":
			body = `{"_id":"empty","drive":true,"owner":true,"members":[{"email":"not-a-person@example.test","status":"owner"}]}`
		case "/fixture-owner/io-cozy-settings/io.cozy.settings.instance":
			body = `{"email":"owner@example.test"}`
		case "/fixture-owner/io-cozy-sharings/mirror":
			body = `{"_id":"mirror","drive":true,"members":[{"email":"private@example.test","status":"owner"}]}`
		case "/fixture-owner/io-cozy-sharings/classic":
			body = `{"_id":"classic","owner":true,"members":[{"email":"private@example.test","status":"owner"}]}`
		case "/fixture-owner/io-cozy-sharings/missing":
			status, body = http.StatusNotFound, `{"error":"not_found","reason":"missing"}`
		case "/fixture-owner/io-cozy-sharings/missing-db":
			status, body = http.StatusNotFound, `{"error":"not_found","reason":"Database does not exist."}`
		case "/fixture-owner/io-cozy-sharings/unavailable":
			status, body = http.StatusServiceUnavailable, `{"error":"unavailable","reason":"fixture"}`
		default:
			return nil, fmt.Errorf("unexpected CouchDB path: %s", requestPath)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})

	owner := &instance.Instance{Domain: "owner.example.test", Prefix: "fixture-owner"}
	org := &instance.Instance{Domain: "team.example.test", OrgID: "team", Prefix: "fixture-org"}
	person := driveStateMember{member: "https://owner.example.test", email: "owner@example.test", status: "owner"}
	invited := driveStateMember{email: "invited@example.test", readOnly: true, status: "pending"}
	former := driveStateMember{member: "https://former.example.test", status: "revoked"}
	for _, tc := range []struct {
		name      string
		owner     *instance.Instance
		limit     int
		members   []driveStateMember
		truncated bool
	}{
		{"complete", owner, 4, []driveStateMember{person, invited, former}, false},
		{"complete at limit", owner, 3, []driveStateMember{person, invited, former}, false},
		{"truncated", owner, 2, []driveStateMember{person, invited}, true},
		{"organization owner is not a person", org, 2, []driveStateMember{invited, former}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, err := readOwnedDriveState(tc.owner, "project", tc.limit)
			require.NoError(t, err)
			require.NotNil(t, state)
			require.Equal(t, "project", state.sharingID)
			require.Equal(t, tc.owner.Domain, state.instance)
			require.Equal(t, "Project", state.name)
			require.Equal(t, []string{"root"}, state.fileIDs)
			require.Equal(t, tc.members, state.members)
			require.Equal(t, tc.truncated, state.membersTruncated)
		})
	}

	t.Run("empty owned drive is still a complete state", func(t *testing.T) {
		state, err := readOwnedDriveState(org, "empty", 1)
		require.NoError(t, err)
		require.NotNil(t, state)
		require.Empty(t, state.members)
		require.False(t, state.membersTruncated)
	})
	t.Run("snapshot time precedes the read", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			transport := couch.Transport
			defer func() { couch.Transport = transport }()
			couch.Transport = describeTransport(func(req *http.Request) (*http.Response, error) {
				time.Sleep(time.Second)
				return transport.RoundTrip(req)
			})
			before := time.Now().UTC()
			state, err := readOwnedDriveState(org, "empty", 1)
			require.NoError(t, err)
			require.NotNil(t, state)
			require.Equal(t, time.Second, time.Since(before))
			require.Equal(t, before, state.at)
		})
	})
	for _, id := range []string{"mirror", "classic", "missing", "missing-db"} {
		t.Run(id+" returns no state", func(t *testing.T) {
			requests = nil
			state, err := readOwnedDriveState(owner, id, 2)
			require.NoError(t, err)
			require.Nil(t, state)
			require.Equal(t, []string{"/fixture-owner/io-cozy-sharings/" + id}, requests)
		})
	}
	t.Run("lookup failure is not an absent drive", func(t *testing.T) {
		state, err := readOwnedDriveState(owner, "unavailable", 2)
		require.True(t, couchdb.IsInternalServerError(err), "expected a CouchDB error, got %v", err)
		require.Nil(t, state)
	})
	t.Run("invalid bound does not read", func(t *testing.T) {
		requests = nil
		state, err := readOwnedDriveState(owner, "project", 0)
		require.Error(t, err)
		require.Nil(t, state)
		require.Empty(t, requests)
	})
}
