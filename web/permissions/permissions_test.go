package permissions

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/app"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/oauth"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/crypto"
	"github.com/cozy/cozy-stack/pkg/limits"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/cozy/cozy-stack/web/errors"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/gavv/httpexpect/v2"
	"github.com/golang-jwt/jwt/v5"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPermissions(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())

	testInstance := setup.GetTestInstance()
	scopes := "io.cozy.contacts io.cozy.files:GET io.cozy.events"
	clientVal, token := setup.GetTestClient(scopes)
	clientID := clientVal.ClientID

	ts := setup.GetTestServer("/permissions", Routes)
	ts.Config.Handler.(*echo.Echo).HTTPErrorHandler = errors.ErrorHandler
	t.Cleanup(ts.Close)

	t.Run("CreateShareSetByMobileRevokeByLinkedApp", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		// Create OAuthLinkedClient
		oauthLinkedClient := &oauth.Client{
			ClientName:   "test-linked-shareset",
			RedirectURIs: []string{"https://foobar"},
			SoftwareID:   "registry://drive",
		}
		oauthLinkedClient.Create(testInstance)

		// Install the app
		installer, err := app.NewInstaller(testInstance, app.Copier(consts.WebappType, testInstance), &app.InstallerOptions{
			Operation:  app.Install,
			Type:       consts.WebappType,
			SourceURL:  "registry://drive",
			Slug:       "drive",
			Registries: testInstance.Registries(),
		})
		assert.NoError(t, err)
		_, err = installer.RunSync()
		assert.NoError(t, err)

		// Generate a token for the client
		tok, err := testInstance.MakeJWT(consts.AccessTokenAudience,
			oauthLinkedClient.ClientID, "@io.cozy.apps/drive", "", time.Now())
		assert.NoError(t, err)

		// Request to create a permission
		obj := e.POST("/permissions").
			WithQuery("codes", "email").
			WithHost(testInstance.Domain).
			WithHeader("Authorization", "Bearer "+tok).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(fmt.Sprintf(`{
          "data": {
            "id": "%s",
            "type": "io.cozy.permissions",
            "attributes": {
              "permissions": {
                "files": {
                  "type": "io.cozy.files",
                  "verbs": ["GET"]
                }
              }
            }
          }
        }`, oauthLinkedClient.ClientID))).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		// Assert the permission received does not have the clientID as source_id
		obj.Path("$.data.attributes.source_id").String().NotEqual(oauthLinkedClient.ClientID)
		permID := obj.Path("$.data.id").String().NotEmpty().Raw()

		// Create a webapp token
		webAppToken, err := testInstance.MakeJWT(consts.AppAudience, "drive", "", "", time.Now())
		assert.NoError(t, err)

		// Login to webapp and try to delete the shared link
		e.DELETE("/permissions/"+permID).
			WithHost(testInstance.Domain).
			WithHeader("Authorization", "Bearer "+webAppToken).
			Expect().Status(204)

		// Cleaning
		oauthLinkedClient, err = oauth.FindClientBySoftwareID(testInstance, "registry://drive")
		assert.NoError(t, err)
		oauthLinkedClient.Delete(testInstance)

		uninstaller, err := app.NewInstaller(testInstance, app.Copier(consts.WebappType, testInstance),
			&app.InstallerOptions{
				Operation:  app.Delete,
				Type:       consts.WebappType,
				Slug:       "drive",
				SourceURL:  "registry://drive",
				Registries: testInstance.Registries(),
			},
		)
		assert.NoError(t, err)

		_, err = uninstaller.RunSync()
		assert.NoError(t, err)
	})

	t.Run("CreateShareSetByLinkedAppRevokeByMobile", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		// Create a webapp token
		webAppToken, err := testInstance.MakeJWT(consts.AppAudience, "drive", "", "", time.Now())
		assert.NoError(t, err)

		// Install the app
		installer, err := app.NewInstaller(testInstance, app.Copier(consts.WebappType, testInstance), &app.InstallerOptions{
			Operation:  app.Install,
			Type:       consts.WebappType,
			SourceURL:  "registry://drive",
			Slug:       "drive",
			Registries: testInstance.Registries(),
		})
		assert.NoError(t, err)
		_, err = installer.RunSync()
		assert.NoError(t, err)

		// Request to create a permission
		obj := e.POST("/permissions").
			WithQuery("codes", "email").
			WithHost(testInstance.Domain).
			WithHeader("Authorization", "Bearer "+webAppToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
          "data": {
            "id": "io.cozy.apps/drive",
            "type": "io.cozy.permissions",
            "attributes": {
              "permissions": {
                "files": {
                  "type": "io.cozy.files",
                  "verbs": ["GET"]
                }
              }
            }
          }
        }`)).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		permSourceID := obj.Path("$.data.attributes.source_id").String().NotEmpty().Raw()
		permID := obj.Path("$.data.id").String().NotEmpty().Raw()

		// Create OAuthLinkedClient
		oauthLinkedClient := &oauth.Client{
			ClientName:   "test-linked-shareset2",
			RedirectURIs: []string{"https://foobar"},
			SoftwareID:   "registry://drive",
		}
		oauthLinkedClient.Create(testInstance)

		// Generate a token for the client
		tok, err := testInstance.MakeJWT(consts.AccessTokenAudience,
			oauthLinkedClient.ClientID, "@io.cozy.apps/drive", "", time.Now())
		assert.NoError(t, err)

		// Assert the permission received does not have the clientID as source_id
		assert.NotEqual(t, permSourceID, oauthLinkedClient.ClientID)

		// Login to webapp and try to delete the shared link
		e.DELETE("/permissions/"+permID).
			WithHost(testInstance.Domain).
			WithHeader("Authorization", "Bearer "+tok).
			Expect().Status(204)

		// Cleaning
		oauthLinkedClient, err = oauth.FindClientBySoftwareID(testInstance, "registry://drive")
		assert.NoError(t, err)
		oauthLinkedClient.Delete(testInstance)

		uninstaller, err := app.NewInstaller(testInstance, app.Copier(consts.WebappType, testInstance),
			&app.InstallerOptions{
				Operation:  app.Delete,
				Type:       consts.WebappType,
				Slug:       "drive",
				SourceURL:  "registry://drive",
				Registries: testInstance.Registries(),
			},
		)
		assert.NoError(t, err)

		_, err = uninstaller.RunSync()
		assert.NoError(t, err)
	})

	t.Run("GetPermissions", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		obj := e.GET("/permissions/self").
			WithHeader("Authorization", "Bearer "+token).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		perms := obj.Path("$.data.attributes.permissions").Object()

		for key, r := range perms.Iter() {
			switch key {
			case "rule1":
				r.Object().ValueEqual("type", "io.cozy.files")
				r.Object().ValueEqual("verbs", []interface{}{"GET"})
			case "rule0":
				r.Object().ValueEqual("type", "io.cozy.contacts")
			default:
				r.Object().ValueEqual("type", "io.cozy.events")
			}
		}
	})

	t.Run("GetPermissionsForRevokedClient", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		tok, err := testInstance.MakeJWT(consts.AccessTokenAudience,
			"revoked-client",
			"io.cozy.contacts io.cozy.files:GET",
			"", time.Now())
		assert.NoError(t, err)

		res := e.GET("/permissions/self").
			WithHeader("Authorization", "Bearer "+tok).
			Expect().Status(400)

		res.Text().Equal(`Invalid JWT token`)
		res.Header("WWW-Authenticate").Equal(`Bearer error="invalid_token"`)
	})

	t.Run("GetPermissionsForExpiredToken", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		pastTimestamp := time.Now().Add(-30 * 24 * time.Hour) // in seconds

		tok, err := testInstance.MakeJWT(consts.AccessTokenAudience,
			clientID, "io.cozy.contacts io.cozy.files:GET", "", pastTimestamp)
		assert.NoError(t, err)

		res := e.GET("/permissions/self").
			WithHeader("Authorization", "Bearer "+tok).
			Expect().Status(400)

		res.Text().Equal("Expired token")
		res.Header("WWW-Authenticate").Equal(`Bearer error="invalid_token" error_description="The access token expired"`)
	})

	t.Run("BadPermissionsBearer", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		e.GET("/permissions/self").
			WithHeader("Authorization", "Bearer barbage").
			Expect().Status(400)
	})

	t.Run("ShareLinkOnFilesReferencedByApp", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)
		fs := testInstance.VFS()
		slug := "referenced-app"
		appRef := couchdb.DocReference{Type: consts.Apps, ID: consts.Apps + "/" + slug}

		dir, err := vfs.NewDirDoc(fs, "referenced-app-dir", "", nil)
		require.NoError(t, err)
		dir.ReferencedBy = []couchdb.DocReference{appRef}
		require.NoError(t, fs.CreateDir(dir))
		createFile := func(name, dirID string) string {
			doc, err := vfs.NewFileDoc(name, dirID, 0, nil, "text/plain", "text", time.Now(), false, false, false, nil)
			require.NoError(t, err)
			f, err := fs.CreateFile(doc, nil)
			require.NoError(t, err)
			require.NoError(t, f.Close())
			return doc.ID()
		}
		inside := createFile("inside.txt", dir.ID())
		inside2 := createFile("inside2.txt", dir.ID())
		outside := createFile("outside-referenced-app.txt", consts.RootDirID)

		_, err = permission.CreateWebappSet(testInstance, slug, permission.Set{
			permission.Rule{
				Type:     consts.Files,
				Verbs:    permission.Verbs(permission.GET),
				Selector: "referenced_by",
				Values:   []string{appRef.ID},
			},
		}, "1.0.0")
		require.NoError(t, err)
		appToken, err := testInstance.MakeJWT(consts.AppAudience, slug, "", "", time.Now())
		require.NoError(t, err)

		shareLink := func(id, verb string) *httpexpect.Response {
			return e.POST("/permissions").
				WithQuery("codes", "email").
				WithHeader("Authorization", "Bearer "+appToken).
				WithHeader("Content-Type", "application/json").
				WithBytes([]byte(fmt.Sprintf(`{
          "data": {
            "type": "io.cozy.permissions",
            "attributes": {
              "permissions": {
                "files": {"type": "io.cozy.files", "verbs": [%q], "values": [%q]}
              }
            }
          }
        }`, verb, id))).
				Expect()
		}

		shareLink(outside, "GET").Status(403)
		shareLink(inside, "PUT").Status(403)
		shareLink(inside, "ALL").Status(403)
		shareLink(outside, "ALL").Status(403)
		shareLink(consts.RootDirID, "ALL").Status(403)
		permID := shareLink(inside, "GET").Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.data.id").String().NotEmpty().Raw()

		patchLink := func(id, verb string) *httpexpect.Response {
			return e.PATCH("/permissions/"+permID).
				WithHeader("Authorization", "Bearer "+appToken).
				WithHeader("Content-Type", "application/json").
				WithBytes([]byte(fmt.Sprintf(`{
          "data": {
            "attributes": {
              "permissions": {
                "other": {"type": "io.cozy.files", "verbs": [%q], "values": [%q]}
              }
            }
          }
        }`, verb, id))).
				Expect()
		}

		patchLink(inside2, "GET").Status(200)
		patchLink(outside, "GET").Status(403)
		patchLink(inside2, "ALL").Status(403)
		patchLink(outside, "ALL").Status(403)
		patchLink(consts.RootDirID, "ALL").Status(403)
	})

	t.Run("CreateSubPermission", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		id, codes, err := createTestSubPermissions(e, token, "alice,bob")
		require.NoError(t, err)

		aCode := codes.Value("alice").String().NotEmpty().Raw()
		bCode := codes.Value("bob").String().NotEmpty().Raw()
		otherID, otherCodes, err := createTestSubPermissions(e, token, "alice")
		require.NoError(t, err)
		otherCode := otherCodes.Value("alice").String().NotEmpty().Raw()

		assert.NotEqual(t, aCode, token)
		assert.NotEqual(t, bCode, token)
		assert.NotEqual(t, aCode, bCode)
		assert.NotEqual(t, id, otherID)
		assert.NotEqual(t, aCode, otherCode)
		for _, share := range []struct {
			permissionID string
			code         string
		}{{id, aCode}, {id, bCode}, {otherID, otherCode}} {
			var claims permission.Claims
			err := crypto.ParseJWT(share.code, func(_ *jwt.Token) (interface{}, error) {
				return testInstance.PickKey(consts.ShareAudience)
			}, &claims)
			require.NoError(t, err)
			assert.Equal(t, share.permissionID, claims.ID)
		}

		obj := e.GET("/permissions/self").
			WithHeader("Authorization", "Bearer "+aCode).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		perms := obj.Path("$.data.attributes.permissions").Object()
		perms.Keys().Length().Equal(2)
		perms.Path("$.whatever.type").String().Equal("io.cozy.files")

		e.GET("/permissions/self").
			WithHeader("Authorization", "Bearer "+otherCode).
			Expect().Status(200)
	})

	t.Run("CreateSubSubFail", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		_, codes, err := createTestSubPermissions(e, token, "eve")
		require.NoError(t, err)

		eveCode := codes.Value("eve").String().NotEmpty().Raw()

		e.POST("/permissions").
			WithQuery("codes", codes).
			WithHeader("Authorization", "Bearer "+eveCode).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
      "data": {
        "type": "io.cozy.permissions",
        "attributes": {
          "permissions": {
            "whatever": {
              "type":   "io.cozy.files",
              "verbs":  ["GET"],
              "values": ["io.cozy.music"]
            },
            "otherrule": {
              "type":   "io.cozy.files",
              "verbs":  ["GET"],
              "values":  ["some-other-dir"]
            }
          }
        }
      }
    }`)).
			Expect().Status(403)
	})

	t.Run("PatchNoopFail", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		id, _, err := createTestSubPermissions(e, token, "pierre")
		require.NoError(t, err)

		e.PATCH("/permissions/"+id).
			WithHeader("Authorization", "Bearer "+token).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
		  "data": {
		    "id": "a340d5e0-d647-11e6-b66c-5fc9ce1e17c6",
		    "type": "io.cozy.permissions",
		    "attributes": { }
		    }
		  }
    }`)).
			Expect().Status(400)
	})

	t.Run("BadPatchAddRuleForbidden", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		id, _, err := createTestSubPermissions(e, token, "jacque")
		require.NoError(t, err)

		e.PATCH("/permissions/"+id).
			WithHeader("Authorization", "Bearer "+token).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
        "data": {
          "attributes": {
              "permissions": {
                "otherperm": {
                  "type":"io.cozy.token.cant.do.this"
                }
              }
            }
          }
      }`)).
			Expect().Status(403)
	})

	t.Run("PatchPermissionsOfAnApp", func(t *testing.T) {
		installer, err := app.NewInstaller(testInstance, app.Copier(consts.WebappType, testInstance), &app.InstallerOptions{
			Operation:  app.Install,
			Type:       consts.WebappType,
			SourceURL:  "registry://notes",
			Slug:       "notes",
			Registries: testInstance.Registries(),
		})
		require.NoError(t, err)
		_, err = installer.RunSync()
		require.NoError(t, err)
		t.Cleanup(func() {
			uninstaller, err := app.NewInstaller(testInstance, app.Copier(consts.WebappType, testInstance), &app.InstallerOptions{
				Operation:  app.Delete,
				Type:       consts.WebappType,
				Slug:       "notes",
				SourceURL:  "registry://notes",
				Registries: testInstance.Registries(),
			})
			require.NoError(t, err)
			_, _ = uninstaller.RunSync()
		})
		notesToken, err := testInstance.MakeJWT(consts.AppAudience, "notes", "", "", time.Now())
		require.NoError(t, err)

		e := testutils.CreateTestClient(t, ts.URL)
		linkID, codes, err := createTestSubPermissions(e, token, "visitor")
		require.NoError(t, err)
		linkCode := codes.Value("visitor").String().NotEmpty().Raw()
		otherLinkID, _, err := createTestSubPermissions(e, token, "other")
		require.NoError(t, err)
		exclusiveLinkID := e.POST("/permissions").
			WithQuery("codes", "exclusive").
			WithHeader("Authorization", "Bearer "+token).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{"data": {"type": "io.cozy.permissions", "attributes": {"permissions": {"exclusive": {"type": "io.cozy.files", "verbs": ["GET"], "values": ["io.cozy.music.exclusive"]}}}}}`)).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.data.id").String().Raw()
		_, err = setup.InstallMiniApp()
		require.NoError(t, err)
		miniToken, err := testInstance.MakeJWT(consts.AppAudience, "mini", "", "", time.Now())
		require.NoError(t, err)
		_, err = setup.InstallMiniKonnector()
		require.NoError(t, err)
		konnToken, err := testInstance.MakeJWT(consts.KonnectorAudience, "mini", "", "", time.Now())
		require.NoError(t, err)

		const giveFiles = `{"type": "io.cozy.files", "verbs": ["GET"], "values": ["io.cozy.music"]}`
		for _, tc := range []struct {
			name, path, tok, attributes string
			status                      int
		}{
			{
				"a link code removes a rule of an app", "/permissions/apps/notes", linkCode, `{"permissions": {"contacts": {}}}`, 403,
			},
			{
				"a link code expires an app", "/permissions/apps/notes", linkCode, `{"expires_at": "2000-01-01T00:00:00Z", "permissions": {"none": {}}}`, 403,
			},
			{
				"a link code replaces a rule of an app", "/permissions/apps/notes", linkCode, `{"permissions": {"apps": ` + giveFiles + `}}`, 403,
			},
			{
				"an OAuth client replaces a rule it could not give", "/permissions/apps/notes", token, `{"permissions": {"apps": ` + giveFiles + `}}`, 403,
			},
			{
				"a link code replaces a rule of another link", "/permissions/" + exclusiveLinkID, linkCode, `{"permissions": {"exclusive": ` + giveFiles + `}}`, 403,
			},
			{
				"a link code adds a rule to an app", "/permissions/apps/notes", linkCode, `{"permissions": {"gift": ` + giveFiles + `}}`, 403,
			},
			{
				"a link code adds a rule to another link", "/permissions/" + otherLinkID, linkCode, `{"permissions": {"gift": ` + giveFiles + `}}`, 403,
			},
			{
				"another webapp removes a rule of an app", "/permissions/apps/notes", miniToken, `{"permissions": {"contacts": {}}}`, 403,
			},
			{
				"another webapp sets the password of an app", "/permissions/apps/notes", miniToken, `{"password": "secret", "permissions": {"none": {}}}`, 403,
			},
			{
				"a link code expires another link", "/permissions/" + otherLinkID, linkCode, `{"expires_at": "2000-01-01T00:00:00Z", "permissions": {"none": {}}}`, 403,
			},
			{
				"an OAuth client expires an app", "/permissions/apps/notes", token, `{"expires_at": "2000-01-01T00:00:00Z", "permissions": {"given": ` + giveFiles + `}}`, 403,
			},
			{
				"an OAuth client changes the metadata of an app", "/permissions/apps/notes", token, `{"cozyMetadata": {"createdByApp": "other"}, "permissions": {"given": ` + giveFiles + `}}`, 403,
			},
			{
				"an OAuth client gives an app one of its own rules", "/permissions/apps/notes", token, `{"permissions": {"given": ` + giveFiles + `}}`, 200,
			},
			{
				"an app removes one of its own rules", "/permissions/apps/notes", notesToken, `{"permissions": {"contacts": {}}}`, 200,
			},
			{
				"a konnector removes one of its own rules", "/permissions/konnectors/mini", konnToken, `{"permissions": {"rule0": {}}}`, 200,
			},
			{
				"the creator of a link removes one of its rules", "/permissions/" + linkID, token, `{"permissions": {"otherrule": {}}}`, 200,
			},
			{
				"the creator of a link changes its metadata", "/permissions/" + linkID, token, `{"cozyMetadata": {"createdByApp": "other"}, "permissions": {"given": ` + giveFiles + `}}`, 200,
			},
			{
				"the creator of a link expires it while adding a rule", "/permissions/" + linkID, token, `{"expires_at": "2100-01-01T00:00:00Z", "permissions": {"given": ` + giveFiles + `}}`, 200,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				testutils.CreateTestClient(t, ts.URL).PATCH(tc.path).
					WithHeader("Authorization", "Bearer "+tc.tok).
					WithHeader("Content-Type", "application/json").
					WithBytes([]byte(`{"data": {"attributes": ` + tc.attributes + `}}`)).
					Expect().Status(tc.status)
			})
		}

		t.Run("an OAuth client replaces a rule it could give", func(t *testing.T) {
			patch := func(values string) *httpexpect.Object {
				return testutils.CreateTestClient(t, ts.URL).PATCH("/permissions/apps/notes").
					WithHeader("Authorization", "Bearer "+token).
					WithHeader("Content-Type", "application/json").
					WithBytes([]byte(`{"data": {"attributes": {"permissions": {"replaced": {"type": "io.cozy.files", "verbs": ["GET"], "values": ` + values + `}}}}}`)).
					Expect().Status(200).
					JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
					Object().Path("$.data.attributes").Object()
			}
			attrs := patch(`["io.cozy.music"]`)
			attrs.NotContainsKey("codes")
			attrs.NotContainsKey("shortcodes")
			attrs.NotContainsKey("password")
			patch(`["io.cozy.photos"]`)

			stored, err := permission.GetForWebapp(testInstance, "notes")
			require.NoError(t, err)
			replaced := stored.Permissions.Some(func(r permission.Rule) bool {
				return r.Title == "replaced" && slices.Equal(r.Values, []string{"io.cozy.photos"})
			})
			assert.True(t, replaced, stored.Permissions)
		})
	})

	t.Run("PatchShareLinkReservedDoctypes", func(t *testing.T) {
		_, appToken := setup.GetTestClient("io.cozy.files:GET io.cozy.apps:GET io.cozy.sessions.logins:GET")

		for name, tc := range map[string]struct {
			rule   string
			status int
		}{
			"whole apps doctype": {`{"type": "io.cozy.apps", "verbs": ["GET"]}`, 403},
			"sessions logins":    {`{"type": "io.cozy.sessions.logins", "verbs": ["GET"], "values": ["login-id"]}`, 403},
			"named apps":         {`{"type": "io.cozy.apps", "verbs": ["GET"], "selector": "slug", "values": ["notes"]}`, 200},
		} {
			t.Run(name, func(t *testing.T) {
				e := testutils.CreateTestClient(t, ts.URL)
				id, _, err := createTestSubPermissions(e, appToken, "link")
				require.NoError(t, err)

				e.PATCH("/permissions/"+id).
					WithHeader("Authorization", "Bearer "+appToken).
					WithHeader("Content-Type", "application/json").
					WithBytes([]byte(`{"data": {"attributes": {"permissions": {"added": ` + tc.rule + `}}}}`)).
					Expect().Status(tc.status)
			})
		}
	})

	t.Run("ShareLinkRuleWithoutValues", func(t *testing.T) {
		for name, tc := range map[string]struct {
			rule   string
			status int
		}{
			"empty values":            {`{"type": "io.cozy.contacts", "verbs": ["GET"], "values": []}`, 400},
			"selector without values": {`{"type": "io.cozy.contacts", "verbs": ["GET"], "selector": "name"}`, 400},
			"selector, empty values":  {`{"type": "io.cozy.contacts", "verbs": ["GET"], "selector": "name", "values": []}`, 400},
			"whole doctype":           {`{"type": "io.cozy.contacts", "verbs": ["GET"]}`, 200},
		} {
			t.Run(name, func(t *testing.T) {
				e := testutils.CreateTestClient(t, ts.URL)
				body := []byte(`{"data": {"type": "io.cozy.permissions", "attributes": {"permissions": {"rule": ` + tc.rule + `}}}}`)

				e.POST("/permissions").
					WithQuery("codes", "link").
					WithHeader("Authorization", "Bearer "+token).
					WithHeader("Content-Type", "application/json").
					WithBytes(body).
					Expect().Status(tc.status)

				id, _, err := createTestSubPermissions(e, token, "link")
				require.NoError(t, err)
				e.PATCH("/permissions/"+id).
					WithHeader("Authorization", "Bearer "+token).
					WithHeader("Content-Type", "application/json").
					WithBytes(body).
					Expect().Status(tc.status)
			})
		}
	})

	t.Run("PatchSharingCodeSetsReservedDoctypes", func(t *testing.T) {
		_, appToken := setup.GetTestClient("io.cozy.files:GET io.cozy.apps:GET")
		files := permission.Set{permission.Rule{Type: consts.Files, Verbs: permission.Verbs(permission.GET), Values: []string{"io.cozy.music"}}}

		preview, err := permission.CreateSharePreviewSet(testInstance, "sharing-preview-reserved", map[string]string{"bob": "preview-code"}, nil, permission.Permission{Permissions: files})
		require.NoError(t, err)
		interact, err := permission.CreateShareInteractSet(testInstance, "sharing-interact-reserved", map[string]string{"bob": "interact-code"}, permission.Permission{Permissions: files})
		require.NoError(t, err)

		for name, id := range map[string]string{"preview": preview.ID(), "interact": interact.ID()} {
			t.Run(name, func(t *testing.T) {
				e := testutils.CreateTestClient(t, ts.URL)
				e.PATCH("/permissions/"+id).
					WithHeader("Authorization", "Bearer "+appToken).
					WithHeader("Content-Type", "application/json").
					WithBytes([]byte(`{"data": {"attributes": {"permissions": {"added": {"type": "io.cozy.apps", "verbs": ["GET"]}}}}}`)).
					Expect().Status(403)
			})
		}
	})

	t.Run("PatchRulesOnPermissionsOfOthers", func(t *testing.T) {
		_, otherToken := setup.GetTestClient("io.cozy.tags")
		tagsRule := []byte(`{"data": {"attributes": {"permissions": {"tags": {"type": "io.cozy.tags", "verbs": ["GET"]}}}}}`)
		files := permission.Set{permission.Rule{Type: consts.Files, Verbs: permission.Verbs(permission.GET), Values: []string{"io.cozy.music"}}}
		patch := func(t *testing.T, path, tok string) *httpexpect.Response {
			return testutils.CreateTestClient(t, ts.URL).PATCH(path).
				WithHeader("Authorization", "Bearer "+tok).
				WithHeader("Content-Type", "application/json").
				WithBytes(tagsRule).
				Expect()
		}

		t.Run("share link of another app", func(t *testing.T) {
			id, _, err := createTestSubPermissions(testutils.CreateTestClient(t, ts.URL), token, "link-of-other")
			require.NoError(t, err)
			patch(t, "/permissions/"+id, otherToken).Status(403)
		})

		t.Run("preview codes of a sharing", func(t *testing.T) {
			preview, err := permission.CreateSharePreviewSet(testInstance, "sharing-preview-other", map[string]string{"bob": "preview-other"}, nil, permission.Permission{Permissions: files})
			require.NoError(t, err)
			patch(t, "/permissions/"+preview.ID(), otherToken).Status(403)
		})

		t.Run("interact codes of a sharing", func(t *testing.T) {
			interact, err := permission.CreateShareInteractSet(testInstance, "sharing-interact-other", map[string]string{"bob": "interact-other"}, permission.Permission{Permissions: files})
			require.NoError(t, err)
			patch(t, "/permissions/"+interact.ID(), otherToken).Status(403)
		})

		t.Run("own share link", func(t *testing.T) {
			_, ownToken := setup.GetTestClient("io.cozy.files:GET io.cozy.tags")
			id, _, err := createTestSubPermissions(testutils.CreateTestClient(t, ts.URL), ownToken, "own-link")
			require.NoError(t, err)
			patch(t, "/permissions/"+id, ownToken).Status(200)
		})

		t.Run("permissions of another webapp", func(t *testing.T) {
			installer, err := app.NewInstaller(testInstance, app.Copier(consts.WebappType, testInstance), &app.InstallerOptions{
				Operation:  app.Install,
				Type:       consts.WebappType,
				SourceURL:  "registry://notes",
				Slug:       "notes",
				Registries: testInstance.Registries(),
			})
			require.NoError(t, err)
			_, err = installer.RunSync()
			require.NoError(t, err)
			t.Cleanup(func() {
				uninstaller, err := app.NewInstaller(testInstance, app.Copier(consts.WebappType, testInstance), &app.InstallerOptions{
					Operation:  app.Delete,
					Type:       consts.WebappType,
					Slug:       "notes",
					SourceURL:  "registry://notes",
					Registries: testInstance.Registries(),
				})
				require.NoError(t, err)
				_, _ = uninstaller.RunSync()
			})

			// Giving another app some of its own permissions is how apps
			// cooperate, through intents for example.
			patch(t, "/permissions/apps/notes", otherToken).Status(200)
		})
	})

	t.Run("PatchRefusedLeavesTheSetUntouched", func(t *testing.T) {
		current := &permission.Permission{
			Type:        permission.TypeOauth,
			SourceID:    clientID,
			Permissions: permission.Set{{Type: "io.cozy.contacts", Verbs: permission.ALL}},
		}
		toPatch := &permission.Permission{
			Type:        permission.TypeWebapp,
			SourceID:    "notes",
			Permissions: permission.Set{{Type: "io.cozy.events", Title: "events", Verbs: permission.ALL}},
		}
		body := `{"data": {"attributes": {"cozyMetadata": {"createdByApp": "other"}, "permissions": {"added": {"type": "io.cozy.contacts", "verbs": ["GET"]}}}}}`
		req := httptest.NewRequest(http.MethodPatch, "/permissions/apps/notes", strings.NewReader(body))
		req.Header.Set(echo.HeaderContentType, "application/json")
		c := echo.New().NewContext(req, httptest.NewRecorder())
		middlewares.SetInstance(c, testInstance)
		c.Set("permissions_doc", current)

		handler := patchPermission(func(prefixer.Prefixer, string) (*permission.Permission, error) {
			return toPatch, nil
		}, "slug")
		require.ErrorIs(t, handler(c), permission.ErrNotParent)
		assert.Len(t, toPatch.Permissions, 1)
		assert.Equal(t, "events", toPatch.Permissions[0].Title)
	})

	t.Run("PatchAddRule", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		id, _, err := createTestSubPermissions(e, token, "paul")
		require.NoError(t, err)

		obj := e.PATCH("/permissions/"+id).
			WithHeader("Authorization", "Bearer "+token).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
		  "data": {
		    "attributes": {
						"permissions": {
							"otherperm": {
								"type":"io.cozy.contacts"
							}
						}
					}
		    }
      }`)).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		perms := obj.Path("$.data.attributes.permissions").Object()
		perms.Keys().Length().Equal(3)
		perms.Path("$.whatever.type").String().Equal("io.cozy.files")
		perms.Path("$.otherperm.type").String().Equal("io.cozy.contacts")
	})

	t.Run("PatchReplaceRule", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		id, _, err := createTestSubPermissions(e, token, "paul")
		require.NoError(t, err)

		// A rule with the title of an existing one replaces it: the response
		// must not have the title twice.
		body := e.PATCH("/permissions/"+id).
			WithHeader("Authorization", "Bearer "+token).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{"data": {"attributes": {"permissions": {
				"whatever": {"type": "io.cozy.contacts", "verbs": ["GET"]}
			}}}}`)).
			Expect().Status(200).
			Body().Raw()
		assert.Equal(t, 1, strings.Count(body, `"whatever":`), body)

		obj := e.GET("/permissions/"+id).
			WithHeader("Authorization", "Bearer "+token).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()
		obj.Path("$.data.attributes.permissions.whatever.type").String().Equal("io.cozy.contacts")
	})

	t.Run("PatchRemoveRule", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		id, _, err := createTestSubPermissions(e, token, "paul")
		require.NoError(t, err)

		obj := e.PATCH("/permissions/"+id).
			WithHeader("Authorization", "Bearer "+token).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
		  "data": {
		    "attributes": {
						"permissions": {
							"otherrule": { }
						}
					}
		    }
      }`)).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		perms := obj.Path("$.data.attributes.permissions").Object()
		perms.Keys().Length().Equal(1)
		perms.Path("$.whatever.type").String().Equal("io.cozy.files")
	})

	t.Run("PatchChangesCodes", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		id, codes, err := createTestSubPermissions(e, token, "john,jane")
		require.NoError(t, err)

		codes.Value("john").String().NotEmpty()
		janeToken := codes.Value("jane").String().NotEmpty().Raw()

		e.PATCH("/permissions/"+id).
			WithHeader("Authorization", "Bearer "+janeToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
			"data": {
				"attributes": {
						"codes": {
							"john": "set-token"
						}
					}
				}
      }`)).
			Expect().Status(403)

		obj := e.PATCH("/permissions/"+id).
			WithHeader("Authorization", "Bearer "+token).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
		  "data": {
		    "attributes": {
						"codes": {
							"john": "set-token"
						}
					}
		    }
      }`)).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		obj.Path("$.data.id").String().Equal(id)

		codes = obj.Path("$.data.attributes.codes").Object()
		codes.Value("john").String().NotEmpty()
		codes.NotContainsKey("jane")
	})

	t.Run("Revoke", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		id, codes, err := createTestSubPermissions(e, token, "igor")
		require.NoError(t, err)

		igorToken := codes.Value("igor").String().NotEmpty().Raw()

		e.DELETE("/permissions/"+id).
			WithHeader("Authorization", "Bearer "+igorToken).
			WithHeader("Content-Type", "application/json").
			Expect().Status(403)

		e.DELETE("/permissions/"+id).
			WithHeader("Authorization", "Bearer "+token).
			WithHeader("Content-Type", "application/json").
			Expect().Status(204)
	})

	t.Run("RevokeByAnotherApp", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		id, _, err := createTestSubPermissions(e, token, "roger")
		require.NoError(t, err)

		installer, err := app.NewInstaller(testInstance, app.Copier(consts.WebappType, testInstance), &app.InstallerOptions{
			Operation:  app.Install,
			Type:       consts.WebappType,
			SourceURL:  "registry://notes",
			Slug:       "notes",
			Registries: testInstance.Registries(),
		})
		assert.NoError(t, err)
		_, err = installer.RunSync()
		require.NoError(t, err)

		notesToken, err := testInstance.MakeJWT(consts.AppAudience, "notes", "", "", time.Now())
		assert.NoError(t, err)

		e.DELETE("/permissions/"+id).
			WithHeader("Authorization", "Bearer "+notesToken).
			Expect().Status(204)

		// Cleaning
		uninstaller, err := app.NewInstaller(testInstance, app.Copier(consts.WebappType, testInstance),
			&app.InstallerOptions{
				Operation:  app.Delete,
				Type:       consts.WebappType,
				Slug:       "notes",
				SourceURL:  "registry://notes",
				Registries: testInstance.Registries(),
			},
		)
		assert.NoError(t, err)
		_, err = uninstaller.RunSync()
		assert.NoError(t, err)
	})

	t.Run("GetPermissionsWithShortCode", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		id, _, _ := createTestSubPermissions(e, token, "daniel")
		perm, _ := permission.GetByID(testInstance, id)

		assert.NotNil(t, perm.ShortCodes)

		e.GET("/permissions/self").
			WithHeader("Authorization", "Bearer "+perm.ShortCodes["daniel"]).
			Expect().Status(200)
	})

	t.Run("GetPermissionsWithBadShortCode", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		id, _, _ := createTestSubPermissions(e, token, "alice")
		perm, _ := permission.GetByID(testInstance, id)

		assert.NotNil(t, perm.ShortCodes)

		e.GET("/permissions/self").
			WithHeader("Authorization", "Bearer foobar").
			Expect().Status(400)
	})

	t.Run("GetTokenFromShortCode", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		id, _, _ := createTestSubPermissions(e, token, "alice")
		perm, _ := permission.GetByID(testInstance, id)

		tok, _ := permission.GetTokenFromShortcode(testInstance, perm.ShortCodes["alice"])
		assert.Equal(t, perm.Codes["alice"], tok)
	})

	t.Run("GetBadShortCode", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		_, _, err := createTestSubPermissions(e, token, "alice")
		assert.NoError(t, err)
		shortcode := "coincoin"

		tok, err := permission.GetTokenFromShortcode(testInstance, shortcode)
		assert.Empty(t, tok)
		assert.NotNil(t, err)
		assert.Contains(t, err.Error(), "no permission doc for shortcode")
	})

	t.Run("GetMultipleShortCode", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		id, _, _ := createTestSubPermissions(e, token, "alice")
		id2, _, _ := createTestSubPermissions(e, token, "alice")
		perm, _ := permission.GetByID(testInstance, id)
		perm2, _ := permission.GetByID(testInstance, id2)

		perm2.ShortCodes["alice"] = perm.ShortCodes["alice"]
		assert.NoError(t, couchdb.UpdateDoc(testInstance, perm2))

		_, err := permission.GetTokenFromShortcode(testInstance, perm.ShortCodes["alice"])

		assert.NotNil(t, err)
		assert.Contains(t, err.Error(), "several permission docs for shortcode")
	})

	t.Run("CannotFindToken", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		id, _, _ := createTestSubPermissions(e, token, "alice")
		perm, _ := permission.GetByID(testInstance, id)
		perm.Codes = map[string]string{}
		assert.NoError(t, couchdb.UpdateDoc(testInstance, perm))

		_, err := permission.GetTokenFromShortcode(testInstance, perm.ShortCodes["alice"])
		assert.NotNil(t, err)
		assert.Contains(t, err.Error(), "Cannot find token for shortcode")
	})

	t.Run("TinyShortCodeOK", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		id, codes, _ := createTestTinyCode(e, token, "elise", "30m")
		code := codes.Value("elise").String().NotEmpty().Raw()
		assert.Len(t, code, 6)

		perm, _ := permission.GetByID(testInstance, id)
		assert.Equal(t, code, perm.ShortCodes["elise"])

		assert.NotNil(t, perm.ShortCodes)

		e.GET("/permissions/self").
			WithHeader("Authorization", "Bearer "+perm.ShortCodes["elise"]).
			Expect().Status(200)

		tok, _ := permission.GetTokenFromShortcode(testInstance, perm.ShortCodes["elise"])
		assert.Equal(t, perm.Codes["elise"], tok)
	})

	t.Run("TinyShortCodeGuesses", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)
		limiter := config.GetRateLimiter()
		t.Cleanup(func() {
			limiter.ResetCounter(testInstance, limits.TinyCodeType)
			config.GetConfig().CacheStorage.Clear("tiny-codes-blocked:" + testInstance.DomainName())
		})

		_, codes, _ := createTestTinyCode(e, token, "gaston", "30m")
		code := codes.Value("gaston").String().NotEmpty().Raw()
		self := func(code string) *httpexpect.Response {
			return e.GET("/permissions/self").WithHeader("Authorization", "Bearer "+code).Expect()
		}

		for i := int64(0); i < limits.GetMaximumLimit(limits.TinyCodeType); i++ {
			require.NoError(t, limiter.CheckRateLimit(testInstance, limits.TinyCodeType))
		}
		// The right codes don't count.
		self(code).Status(200)
		self(code).Status(200)

		self("000000").Status(403)
		self("000000").Status(429)
		self("000000.").Status(429)
		self(code).Status(429)
		self(code + ".").Status(429)
		// The other instances are not blocked.
		other := testutils.NewSetup(t, t.Name()).GetTestInstance()
		_, err := middlewares.TransformShortcodeToJWT(other, "000000")
		var httpErr *echo.HTTPError
		require.ErrorAs(t, err, &httpErr)
		assert.Equal(t, http.StatusForbidden, httpErr.Code)
		// The long codes can't be guessed, they still work.
		self("abcdefghijkl").Status(403)
	})

	t.Run("TinyShortCodeInvalid", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		_, codes, _ := createTestTinyCode(e, token, "fanny", "24h")
		code := codes.Value("fanny").String().NotEmpty().Raw()
		assert.Len(t, code, 12)
	})

	t.Run("InvalidTTL", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		for _, ttl := range []string{"foo", "-1h", "0s"} {
			e.POST("/permissions").
				WithQuery("codes", "link").
				WithQuery("ttl", ttl).
				WithHeader("Authorization", "Bearer "+token).
				WithHeader("Content-Type", "application/json").
				WithBytes([]byte(`{"data": {"type": "io.cozy.permissions", "attributes": {"permissions": {"f": {"type": "io.cozy.files", "verbs": ["GET"], "values": ["io.cozy.music"]}}}}}`)).
				Expect().Status(422)
		}
	})

	t.Run("TinyShortCodeExpiration", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)
		id, codes, _ := createTestTinyCode(e, token, "hugo", "30m")
		code := codes.Value("hugo").String().NotEmpty().Raw()
		perm, err := permission.GetByID(testInstance, id)
		require.NoError(t, err)
		// Whatever route or older version has changed the expiration
		for _, tc := range []struct {
			expiresAt interface{}
			status    int
		}{
			{nil, 400},
			{"", 400},
			{time.Now().Add(2 * time.Hour), 400},
			{time.Now().Add(45 * time.Minute), 200},
		} {
			perm.ExpiresAt = tc.expiresAt
			require.NoError(t, couchdb.UpdateDoc(testInstance, perm))
			e.GET("/permissions/self").
				WithHeader("Authorization", "Bearer "+code).
				Expect().Status(tc.status)
		}
	})

	t.Run("GetForOauth", func(t *testing.T) {
		// Install app
		installer, err := app.NewInstaller(testInstance, app.Copier(consts.WebappType, testInstance), &app.InstallerOptions{
			Operation:  app.Install,
			Type:       consts.WebappType,
			SourceURL:  "registry://settings",
			Slug:       "settings",
			Registries: testInstance.Registries(),
		})
		assert.NoError(t, err)
		installer.Run()

		// Get app manifest
		manifest, err := app.GetBySlug(testInstance, "settings", consts.WebappType)
		assert.NoError(t, err)

		// Create OAuth client
		var oauthClient oauth.Client

		u := "https://example.org/oauth/callback"

		oauthClient.RedirectURIs = []string{u}
		oauthClient.ClientName = "cozy-test-2"
		oauthClient.SoftwareID = "registry://settings"
		oauthClient.Create(testInstance)

		parent, err := middlewares.GetForOauth(nil, testInstance, &permission.Claims{
			RegisteredClaims: jwt.RegisteredClaims{
				Audience: jwt.ClaimStrings{consts.AccessTokenAudience},
				Issuer:   testInstance.Domain,
				IssuedAt: jwt.NewNumericDate(time.Now()),
				Subject:  clientID,
			},
			Scope: "@io.cozy.apps/settings",
		}, &oauthClient)
		assert.NoError(t, err)
		assert.True(t, parent.Permissions.HasSameRules(manifest.Permissions()))
	})

	t.Run("ListPermission", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		ev1, _ := createTestEvent(testInstance)
		ev2, _ := createTestEvent(testInstance)
		ev3, _ := createTestEvent(testInstance)

		parent, _ := middlewares.GetForOauth(nil, testInstance, &permission.Claims{
			RegisteredClaims: jwt.RegisteredClaims{
				Audience: jwt.ClaimStrings{consts.AccessTokenAudience},
				Issuer:   testInstance.Domain,
				IssuedAt: jwt.NewNumericDate(time.Now()),
				Subject:  clientID,
			},
			Scope: "io.cozy.events",
		}, clientVal)

		p1 := permission.Set{
			permission.Rule{
				Type:   "io.cozy.events",
				Verbs:  permission.Verbs(permission.DELETE, permission.PATCH),
				Values: []string{ev1.ID()},
			},
		}
		p2 := permission.Set{
			permission.Rule{
				Type:   "io.cozy.events",
				Verbs:  permission.Verbs(permission.GET),
				Values: []string{ev2.ID()},
			},
		}

		perm1 := permission.Permission{
			Permissions: p1,
		}
		perm2 := permission.Permission{
			Permissions: p2,
		}
		codes := map[string]string{"bob": "secret"}
		_, _ = permission.CreateShareSet(testInstance, parent, parent.SourceID, codes, nil, perm1, nil, false)
		_, _ = permission.CreateShareSet(testInstance, parent, parent.SourceID, codes, nil, perm2, nil, false)

		obj := e.POST("/permissions/exists").
			WithHeader("Authorization", "Bearer "+token).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
        "data": [
          { "type": "io.cozy.events", "id": "` + ev1.ID() + `" },
          { "type": "io.cozy.events", "id": "` + ev2.ID() + `" },
          { "type": "io.cozy.events", "id": "non-existing-id" },
          { "type": "io.cozy.events", "id": "another-fake-id" },
          { "type": "io.cozy.events", "id": "` + ev3.ID() + `" }
        ]	
      }`)).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		data := obj.Value("data").Array()
		data.Length().Equal(2)

		res := data.Find(func(_ int, value *httpexpect.Value) bool {
			value.Object().ValueEqual("id", ev1.ID())
			return true
		})
		res.Object().ValueEqual("type", "io.cozy.events")
		res.Object().ValueEqual("verbs", []string{"PATCH", "DELETE"})

		res = data.Find(func(_ int, value *httpexpect.Value) bool {
			value.Object().ValueEqual("id", ev2.ID())
			return true
		})
		res.Object().ValueEqual("type", "io.cozy.events")
		res.Object().ValueEqual("verbs", []string{"GET"})

		obj = e.GET("/permissions/doctype/io.cozy.events/shared-by-link").
			WithHeader("Authorization", "Bearer "+token).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		data = obj.Value("data").Array()
		data.Length().Equal(2)
		data.Element(0).Object().Value("id").String().
			NotEqual(data.Element(1).Object().Value("id").String().Raw())

		obj = e.GET("/permissions/doctype/io.cozy.events/shared-by-link").
			WithQuery("page[limit]", 1).
			WithHeader("Authorization", "Bearer "+token).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		data = obj.Value("data").Array()
		data.Length().Equal(1)
		obj.Path("$.links.next").String().NotEmpty()
	})

	t.Run("ShowPermissions", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)
		id, _, _ := createTestSubPermissions(e, token, "alice")

		obj := e.GET("/permissions/"+id).
			WithHeader("Authorization", "Bearer "+token).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		perms := obj.Path("$.data.attributes.permissions").Object()

		for _, r := range perms.Iter() {
			r.Object().ValueEqual("type", "io.cozy.files")
			r.Object().ValueEqual("verbs", []interface{}{"GET"})
		}
	})

	t.Run("ShowPermissionsFail", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)
		id, _, _ := createTestSubPermissions(e, token, "alice")
		_, otherToken := setup.GetTestClient("io.cozy.tags")

		e.GET("/permissions/"+id).
			WithHeader("Authorization", "Bearer "+otherToken).
			Expect().Status(403)
	})

	t.Run("CreatePermissionWithoutMetadata", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		// Install the app
		installer, err := app.NewInstaller(testInstance, app.Copier(consts.WebappType, testInstance), &app.InstallerOptions{
			Operation:  app.Install,
			Type:       consts.WebappType,
			SourceURL:  "registry://drive",
			Slug:       "drive",
			Registries: testInstance.Registries(),
		})
		assert.NoError(t, err)
		_, err = installer.RunSync()
		assert.NoError(t, err)

		tok, err := testInstance.MakeJWT(permission.TypeWebapp,
			"drive", "io.cozy.files", "", time.Now())
		assert.NoError(t, err)

		// Request to create a permission
		obj := e.POST("/permissions").
			WithHeader("Authorization", "Bearer "+tok).
			WithHeader("Content-Type", "application/json").
			WithHost(testInstance.Domain).
			WithBytes([]byte(`{
        "data": {
          "type": "io.cozy.permissions",
          "attributes": {
            "permissions": {
              "files": {
                "type": "io.cozy.files",
                "verbs": ["GET"]
              }
            }
          }
        }
      }`)).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

			// Assert a cozyMetadata has been added
		meta := obj.Path("$.data.attributes.cozyMetadata").Object()
		meta.ValueEqual("createdByApp", "drive")
		meta.ValueEqual("doctypeVersion", "2")
		meta.ValueEqual("metadataVersion", 1)
		meta.Value("createdAt").String().AsDateTime(time.RFC3339).
			InRange(time.Now().Add(-5*time.Second), time.Now().Add(5*time.Second))

		// Clean
		uninstaller, err := app.NewInstaller(testInstance, app.Copier(consts.WebappType, testInstance),
			&app.InstallerOptions{
				Operation:  app.Delete,
				Type:       consts.WebappType,
				Slug:       "drive",
				SourceURL:  "registry://drive",
				Registries: testInstance.Registries(),
			},
		)
		assert.NoError(t, err)

		_, err = uninstaller.RunSync()
		assert.NoError(t, err)
	})

	t.Run("CreatePermissionWithMetadata", func(t *testing.T) {
		e := testutils.CreateTestClient(t, ts.URL)

		// Install the app
		installer, err := app.NewInstaller(testInstance, app.Copier(consts.WebappType, testInstance), &app.InstallerOptions{
			Operation:  app.Install,
			Type:       consts.WebappType,
			SourceURL:  "registry://drive",
			Slug:       "drive",
			Registries: testInstance.Registries(),
		})
		assert.NoError(t, err)
		_, err = installer.RunSync()
		assert.NoError(t, err)

		tok, err := testInstance.MakeJWT(permission.TypeWebapp,
			"drive", "io.cozy.files", "", time.Now())
		assert.NoError(t, err)

		// Request to create a permission
		obj := e.POST("/permissions").
			WithHeader("Authorization", "Bearer "+tok).
			WithHeader("Content-Type", "application/json").
			WithHost(testInstance.Domain).
			WithBytes([]byte(`{
        "data": {
          "type":"io.cozy.permissions",
          "attributes":{
            "permissions":{
              "files":{
                "type":"io.cozy.files",
                "verbs":["GET"]
              }
            },
            "cozyMetadata":{"createdByApp":"foobar"}
          }
        }
      }`)).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		// Assert a cozyMetadata has been added
		meta := obj.Path("$.data.attributes.cozyMetadata").Object()
		meta.ValueEqual("createdByApp", "foobar")
		meta.ValueEqual("doctypeVersion", "2")
		meta.ValueEqual("metadataVersion", 1)

		// Clean
		uninstaller, err := app.NewInstaller(testInstance, app.Copier(consts.WebappType, testInstance),
			&app.InstallerOptions{
				Operation:  app.Delete,
				Type:       consts.WebappType,
				Slug:       "drive",
				SourceURL:  "registry://drive",
				Registries: testInstance.Registries(),
			},
		)
		assert.NoError(t, err)

		_, err = uninstaller.RunSync()
		assert.NoError(t, err)
	})
}

func createTestSubPermissions(e *httpexpect.Expect, tok string, codes string) (string, *httpexpect.Object, error) {
	obj := e.POST("/permissions").
		WithQuery("codes", codes).
		WithHeader("Authorization", "Bearer "+tok).
		WithHeader("Content-Type", "application/json").
		WithBytes([]byte(`{
      "data": {
        "type": "io.cozy.permissions",
        "attributes": {
          "permissions": {
            "whatever": {
              "type":   "io.cozy.files",
              "verbs":  ["GET"],
              "values": ["io.cozy.music"]
            },
            "otherrule": {
              "type":   "io.cozy.files",
              "verbs":  ["GET"],
              "values":  ["some-other-dir"]
            }
          }
        }
      }
    }`)).
		Expect().Status(200).
		JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object()

	data := obj.Value("data").Object()
	id := data.Value("id").String()
	result := obj.Path("$.data.attributes.codes").Object()

	return id.Raw(), result, nil
}

func createTestTinyCode(e *httpexpect.Expect, tok string, codes string, ttl string) (string, *httpexpect.Object, error) {
	obj := e.POST("/permissions").
		WithQuery("codes", codes).
		WithQuery("tiny", true).
		WithQuery("ttl", ttl).
		WithHeader("Authorization", "Bearer "+tok).
		WithHeader("Content-Type", "application/json").
		WithBytes([]byte(`{
      "data": {
        "type": "io.cozy.permissions",
        "attributes": {
          "permissions": {
            "whatever": {
              "type":   "io.cozy.files",
              "verbs":  ["GET"],
              "values": ["id.` + codes + `"]
            }
          }
        }
      }
    }`)).
		Expect().Status(200).
		JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object()

	data := obj.Value("data").Object()
	id := data.Value("id").String()
	result := obj.Path("$.data.attributes.shortcodes").Object()

	return id.Raw(), result, nil
}

func createTestEvent(i *instance.Instance) (*couchdb.JSONDoc, error) {
	e := &couchdb.JSONDoc{
		Type: "io.cozy.events",
		M:    map[string]interface{}{"test": "value"},
	}
	err := couchdb.CreateDoc(i, e)
	return e, err
}
