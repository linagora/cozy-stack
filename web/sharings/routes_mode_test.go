package sharings_test

import (
	"regexp"
	"strings"
	"testing"

	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/cozy/cozy-stack/web/errors"
	"github.com/cozy/cozy-stack/web/sharings"
	"github.com/gavv/httpexpect/v2"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

// The mode of the sharings that a route accepts (see ADR 013).
const (
	syncRoute  = "sync"       // synchronized shares only
	driveRoute = "drive"      // shared drives only
	bothRoute  = "both"       // both modes: checked by the reviewer, not by this test
	noSharing  = "no sharing" // the route has no sharing to check
)

// sharingRoutes gives the mode of every /sharings route. A new route must be
// added here, and a sync or drive route must refuse a sharing of the other mode.
var sharingRoutes = map[string]string{
	"POST /sharings/":                   noSharing,
	"PUT /sharings/:sharing-id":         bothRoute,
	"GET /sharings/:sharing-id":         bothRoute,
	"PATCH /sharings/:sharing-id":       bothRoute,
	"POST /sharings/:sharing-id/answer": bothRoute,

	"POST /sharings/:sharing-id/recipients":                   bothRoute,
	"PUT /sharings/:sharing-id/recipients":                    bothRoute,
	"DELETE /sharings/:sharing-id/recipients":                 bothRoute,
	"DELETE /sharings/:sharing-id/recipients/:index":          bothRoute,
	"DELETE /sharings/:sharing-id/groups/:index":              bothRoute,
	"POST /sharings/:sharing-id/recipients/self/moved":        bothRoute,
	"POST /sharings/:sharing-id/recipients/:index/readonly":   bothRoute,
	"POST /sharings/:sharing-id/recipients/self/readonly":     bothRoute,
	"DELETE /sharings/:sharing-id/recipients/:index/readonly": bothRoute,
	"DELETE /sharings/:sharing-id/recipients/self/readonly":   bothRoute,
	"DELETE /sharings/:sharing-id":                            bothRoute,
	"DELETE /sharings/:sharing-id/recipients/self":            bothRoute,
	"DELETE /sharings/:sharing-id/answer":                     bothRoute,
	"POST /sharings/:sharing-id/public-key":                   bothRoute,

	"POST /sharings/:sharing-id/recipients/delegated":                bothRoute,
	"POST /sharings/:sharing-id/members/:index/invitation":           bothRoute,
	"DELETE /sharings/:sharing-id/groups/:group-index/:member-index": bothRoute,

	"GET /sharings/news":                                 noSharing,
	"GET /sharings/doctype/:doctype":                     noSharing,
	"GET /sharings/recipients/:file-id":                  noSharing,
	"GET /sharings/:sharing-id/recipients/:index/avatar": bothRoute,

	"GET /sharings/:sharing-id/discovery":    bothRoute,
	"POST /sharings/:sharing-id/discovery":   bothRoute,
	"POST /sharings/:sharing-id/preview-url": bothRoute,

	"GET /sharings/drives":       noSharing,
	"GET /sharings/drives/sizes": noSharing,
	"POST /sharings/drives":      noSharing,
	"POST /sharings/drives/move": driveRoute,

	"POST /sharings/drives/:id/accept":                             driveRoute,
	"HEAD /sharings/drives/:id/download/:file-id":                  driveRoute,
	"GET /sharings/drives/:id/download/:file-id":                   driveRoute,
	"HEAD /sharings/drives/:id/download/:file-id/:version-id":      driveRoute,
	"GET /sharings/drives/:id/download/:file-id/:version-id":       driveRoute,
	"POST /sharings/drives/:id/:file-id/versions":                  driveRoute,
	"DELETE /sharings/drives/:id/:file-id/:version-id":             driveRoute,
	"GET /sharings/drives/:id/_changes":                            driveRoute,
	"HEAD /sharings/drives/:id/:file-id":                           driveRoute,
	"GET /sharings/drives/:id/metadata":                            driveRoute,
	"GET /sharings/drives/:id/:file-id":                            driveRoute,
	"GET /sharings/drives/:id/:file-id/size":                       driveRoute,
	"PATCH /sharings/drives/:id/:file-id":                          driveRoute,
	"POST /sharings/drives/:id/":                                   driveRoute,
	"POST /sharings/drives/:id/:file-id":                           driveRoute,
	"PUT /sharings/drives/:id/:file-id":                            driveRoute,
	"POST /sharings/drives/:id/:file-id/copy":                      driveRoute,
	"POST /sharings/drives/:id/upload/metadata":                    driveRoute,
	"POST /sharings/drives/:id/:file-id/drives":                    driveRoute,
	"GET /sharings/drives/:id/:file-id/thumbnails/:secret/:format": driveRoute,
	"POST /sharings/drives/:id/downloads":                          driveRoute,
	"GET /sharings/drives/:id/downloads/:secret/:fake-name":        driveRoute,
	"POST /sharings/drives/:id/archive":                            driveRoute,
	"GET /sharings/drives/:id/archive/:secret/:fake-name":          driveRoute,
	"POST /sharings/drives/:id/trash/:file-id":                     driveRoute,
	"DELETE /sharings/drives/:id/trash/:file-id":                   driveRoute,
	"DELETE /sharings/drives/:id/:file-id":                         driveRoute,
	"POST /sharings/drives/:id/notes":                              driveRoute,
	"GET /sharings/drives/:id/notes/:file-id/open":                 driveRoute,
	"GET /sharings/drives/:id/recipients/:file-id":                 driveRoute,
	"GET /sharings/drives/:id/office/:file-id/open":                driveRoute,
	"GET /sharings/drives/:id/editor/:file-id/open":                driveRoute,
	"GET /sharings/drives/:id/shortcuts/:file-id":                  driveRoute,
	"GET /sharings/drives/:id/realtime":                            driveRoute,
	"GET /sharings/drives/:id/permissions":                         driveRoute,
	"POST /sharings/drives/:id/permissions":                        driveRoute,
	"PATCH /sharings/drives/:id/permissions/:perm-id":              driveRoute,
	"DELETE /sharings/drives/:id/permissions/:perm-id":             driveRoute,

	"POST /sharings/:sharing-id/_revs_diff":                syncRoute,
	"POST /sharings/:sharing-id/_bulk_docs":                syncRoute,
	"GET /sharings/:sharing-id/io.cozy.files/:id":          syncRoute,
	"PUT /sharings/:sharing-id/io.cozy.files/:id/metadata": syncRoute,
	"PUT /sharings/:sharing-id/io.cozy.files/:id":          syncRoute,
	"PUT /sharings/:sharing-id/metadata":                   bothRoute,
	"POST /sharings/:sharing-id/reupload":                  syncRoute,
	"DELETE /sharings/:sharing-id/initial":                 syncRoute,
}

// driveRouteRefusals lists the drive routes that don't refuse a synchronized
// share with the 404 of the drive proxy.
var driveRouteRefusals = map[string]int{
	"POST /sharings/drives/:id/accept": 400,
}

var routeParam = regexp.MustCompile(`:[a-z-]+`)

func TestSharingRoutesCheckTheMode(t *testing.T) {
	registered := map[string]bool{}
	router := echo.New()
	sharings.Routes(router.Group("/sharings"))
	for _, r := range router.Routes() {
		if r.Method == echo.RouteNotFound {
			continue
		}
		key := r.Method + " " + r.Path
		registered[key] = true
		require.Contains(t, sharingRoutes, key, "add the route to sharingRoutes, with its mode")
	}
	for key := range sharingRoutes {
		require.True(t, registered[key], "%s is not a route anymore", key)
	}

	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	ts := setup.GetTestServer("/sharings", sharings.Routes)
	ts.Config.Handler.(*echo.Echo).HTTPErrorHandler = errors.ErrorHandler
	t.Cleanup(ts.Close)

	filesRule := sharing.Rule{Title: "files", DocType: consts.Files, Values: []string{"some-dir"}}

	drive := sharing.Sharing{Drive: true, Rules: []sharing.Rule{filesRule}}
	require.NoError(t, drive.BeOwner(inst, ""))
	drive.Members = append(drive.Members, sharing.Member{
		Status:   sharing.MemberStatusReady,
		Email:    "bob@example.net",
		Instance: "https://bob.example.net/",
	})
	drive.Credentials = []sharing.Credentials{{}}
	require.NoError(t, couchdb.CreateDoc(inst, &drive))
	cli, err := sharing.CreateOAuthClient(inst, &drive.Members[1])
	require.NoError(t, err)
	driveToken, err := sharing.CreateAccessToken(inst, cli, drive.SID, permission.ALL)
	require.NoError(t, err)

	// A synchronized share on a recipient, with a state, so that accepting it
	// as a drive goes up to the check of the mode.
	synced := sharing.Sharing{
		Active: true,
		Rules:  []sharing.Rule{filesRule},
		Members: []sharing.Member{
			{Status: sharing.MemberStatusOwner, Instance: "https://alice.example.net/"},
			{Status: sharing.MemberStatusReady, Instance: inst.PageURL("/", nil)},
		},
		Credentials: []sharing.Credentials{{State: "state"}},
	}
	require.NoError(t, couchdb.CreateDoc(inst, &synced))
	appToken := generateAppToken(inst, "drive", consts.Files)

	e := httpexpect.Default(t, ts.URL)
	for key, mode := range sharingRoutes {
		if mode != syncRoute && mode != driveRoute {
			continue
		}
		t.Run(key, func(t *testing.T) {
			method, path, _ := strings.Cut(key, " ")
			other, token, status := drive.SID, driveToken.AccessToken, 403
			if mode == driveRoute {
				other, token, status = synced.SID, appToken, 404
			}
			if s, ok := driveRouteRefusals[key]; ok {
				status = s
			}
			path = strings.NewReplacer(":sharing-id", other, "/drives/:id", "/drives/"+other).Replace(path)
			path = routeParam.ReplaceAllString(path, "x")
			// A move checks the mode of each side that has a sharing
			bodies := []echo.Map{nil}
			if key == "POST /sharings/drives/move" {
				alice := "https://alice.example.net"
				bodies = []echo.Map{
					{"source": echo.Map{"instance": alice, "sharing_id": other, "file_id": "x"}, "dest": echo.Map{"dir_id": "x"}},
					{"source": echo.Map{"file_id": "x"}, "dest": echo.Map{"instance": alice, "sharing_id": other, "dir_id": "x"}},
				}
			}
			for _, body := range bodies {
				req := e.Request(method, path).WithHeader("Authorization", "Bearer "+token)
				if body != nil {
					req = req.WithJSON(body)
				}
				res := req.Expect().Status(status)
				// The message tells the refusal of the mode from one of the permissions
				switch {
				case method == "HEAD":
				case status == 404:
					res.Body().Contains("not a drive")
				case status == 403:
					res.Body().ContainsFold("a drive is not replicated")
				}
			}
		})
	}
}

func TestSameStackDriveProxyChecksTheOwnerSharing(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	env := setupSharedDrivesEnv(t)
	_, eB, _ := env.createClients(t)

	// Betty's copy points to the owner's domain, so that the request takes the
	// same stack shortcut instead of the HTTP proxy.
	bettySharing, err := sharing.FindSharing(env.betty, env.firstSharingID)
	require.NoError(t, err)
	bettySharing.Members[0].Instance = "http://" + env.acme.Domain
	require.NoError(t, couchdb.UpdateDoc(env.betty, bettySharing))

	changes := func(status int) *httpexpect.Response {
		return eB.GET("/sharings/drives/"+env.firstSharingID+"/_changes").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(status)
	}
	// The request works for a drive: the 404 below comes from the mode
	changes(200)

	ownerSharing, err := sharing.FindSharing(env.acme, env.firstSharingID)
	require.NoError(t, err)
	ownerSharing.Drive = false
	require.NoError(t, couchdb.UpdateDoc(env.acme, ownerSharing))
	changes(404).Body().Contains("not a drive")
}
