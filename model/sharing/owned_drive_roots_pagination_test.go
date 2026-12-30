package sharing

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type ownedDrivePageTransport func(*http.Request) (*http.Response, error)

func (f ownedDrivePageTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestOwnedDriveRootsDeletedBoundary(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := &instance.Instance{Domain: "owned-drive-roots-boundary." + uuid.NewString() + ".test"}
	require.NoError(t, couchdb.CreateDB(inst, consts.Sharings))
	t.Cleanup(func() { require.NoError(t, couchdb.DeleteDB(inst, consts.Sharings)) })
	for i := range 102 {
		s := &Sharing{
			SID: fmt.Sprintf("drive-%03d", i), Active: true, Owner: true, Drive: true,
			Rules: []Rule{{DocType: consts.Files, Values: []string{fmt.Sprintf("root-%03d", i)}}},
		}
		require.NoError(t, couchdb.CreateNamedDoc(inst, s))
	}
	client := config.CouchClient()
	original := client.Transport
	upstream := original
	if upstream == nil {
		upstream = http.DefaultTransport
	}
	t.Cleanup(func() { client.Transport = original })
	pages := 0
	client.Transport = ownedDrivePageTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/io-cozy-sharings/_find") {
			pages++
			if pages == 2 {
				var boundary Sharing
				require.NoError(t, couchdb.GetDoc(inst, consts.Sharings, "drive-099", &boundary))
				require.NoError(t, couchdb.DeleteDoc(inst, &boundary))
				err := couchdb.GetDoc(inst, consts.Sharings, boundary.ID(), &Sharing{})
				require.True(t, couchdb.IsDeletedError(err), "%v", err)
			}
		}
		return upstream.RoundTrip(req)
	})
	roots, err := LoadOwnedDriveRoots(inst)
	require.NoError(t, err)
	require.Equal(t, 2, pages, "the deletion must occur between pages")
	require.True(t, roots.IsDirectoryDriveRoot("root-100"), "lost the first surviving drive on page two")
	require.True(t, roots.IsDirectoryDriveRoot("root-101"), "lost the last drive")
}

func TestOwnedDriveRootsNullPage(t *testing.T) {
	config.UseTestFile(t)
	inst := &instance.Instance{Domain: "owned-drive-roots-page.test"}
	client := config.CouchClient()
	original := client.Transport
	t.Cleanup(func() { client.Transport = original })
	var docs []Sharing
	for i := range 100 {
		docs = append(docs, Sharing{
			SID:   fmt.Sprintf("drive-%03d", i),
			Rules: []Rule{{DocType: consts.Files, Values: []string{fmt.Sprintf("root-%03d", i)}}},
		})
	}
	first, err := json.Marshal(struct {
		Docs     []Sharing `json:"docs"`
		Bookmark string    `json:"bookmark"`
	}{docs, "fixture-first-page"})
	require.NoError(t, err)
	pages := 0
	client.Transport = ownedDrivePageTransport(func(req *http.Request) (*http.Response, error) {
		defer req.Body.Close()
		require.Equal(t, http.MethodPost, req.Method)
		require.True(t, strings.HasSuffix(req.URL.Path, "/io-cozy-sharings/_find"))
		pages++
		switch pages {
		case 1:
			return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(first))}, nil
		case 2:
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"docs":null}`))}, nil
		default:
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"docs":[]}`))}, nil
		}
	})
	roots, err := LoadOwnedDriveRoots(inst)
	require.ErrorContains(t, err, "owned drive page has no document array")
	require.Nil(t, roots, "do not return the roots collected before the invalid page")
	roots, err = LoadOwnedDriveRoots(inst)
	require.NoError(t, err)
	require.Empty(t, roots.byRoot)
}
