package sharings_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/assets/dynamic"
	build "github.com/cozy/cozy-stack/pkg/config"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/couchdb/revision"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/cozy/cozy-stack/web"
	"github.com/cozy/cozy-stack/web/errors"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/cozy/cozy-stack/web/permissions"
	"github.com/cozy/cozy-stack/web/sharings"
	"github.com/cozy/cozy-stack/web/statik"
	"github.com/gavv/httpexpect/v2"
	"github.com/gofrs/uuid/v5"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReplicator(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	// Things for the replicator tests
	var replSharingID, replAccessToken string
	var fileSharingID, fileAccessToken string
	var dirID string
	var xorKey []byte

	const replDoctype = "io.cozy.replicator.tests"

	config.UseTestFile(t)
	build.BuildMode = build.ModeDev
	config.GetConfig().Assets = "../../assets"
	_ = web.LoadSupportedLocales()
	testutils.NeedCouchdb(t)
	render, _ := statik.NewDirRenderer("../../assets")
	middlewares.BuildTemplates()

	// Prepare Alice's instance
	setup := testutils.NewSetup(t, t.Name()+"_alice")
	aliceInstance := setup.GetTestInstance(&lifecycle.Options{
		Email:      "alice@example.net",
		PublicName: "Alice",
	})
	charlieContact = createContact(t, aliceInstance, "Charlie", "charlie@example.net")
	daveContact = createContact(t, aliceInstance, "Dave", "dave@example.net")
	tsA := setup.GetTestServerMultipleRoutes(map[string]func(*echo.Group){
		"/sharings":    sharings.Routes,
		"/permissions": permissions.Routes,
	})
	tsA.Config.Handler.(*echo.Echo).Renderer = render
	tsA.Config.Handler.(*echo.Echo).HTTPErrorHandler = errors.ErrorHandler
	t.Cleanup(tsA.Close)

	// Prepare another instance for the replicator tests
	replSetup := testutils.NewSetup(t, t.Name()+"_replicator")
	replInstance := replSetup.GetTestInstance()
	tsR := replSetup.GetTestServerMultipleRoutes(map[string]func(*echo.Group){
		"/sharings": sharings.Routes,
	})
	t.Cleanup(tsR.Close)

	require.NoError(t, dynamic.InitDynamicAssetFS(config.FsURL().String()), "Could not init dynamic FS")
	t.Run("CreateSharingForReplicatorTest", func(t *testing.T) {
		rule := sharing.Rule{
			Title:    "tests",
			DocType:  replDoctype,
			Selector: "foo",
			Values:   []string{"bar", "baz"},
			Add:      "sync",
			Update:   "sync",
			Remove:   "sync",
		}
		s := sharing.Sharing{
			Description: "replicator tests",
			Rules:       []sharing.Rule{rule},
		}
		assert.NoError(t, s.BeOwner(replInstance, ""))
		s.Members = append(s.Members, sharing.Member{
			Status:   sharing.MemberStatusReady,
			Name:     "J. Doe",
			Email:    "j.doe@example.net",
			Instance: "https://j.example.net/",
		})
		s.Credentials = append(s.Credentials, sharing.Credentials{})
		_, err := s.Create(replInstance)
		assert.NoError(t, err)
		replSharingID = s.SID

		cli, err := sharing.CreateOAuthClient(replInstance, &s.Members[1])
		assert.NoError(t, err)
		s.Credentials[0].Client = sharing.ConvertOAuthClient(cli)
		token, err := sharing.CreateAccessToken(replInstance, cli, s.SID, permission.ALL)
		assert.NoError(t, err)
		s.Credentials[0].AccessToken = token
		assert.NoError(t, couchdb.UpdateDoc(replInstance, &s))
		replAccessToken = token.AccessToken
		assert.NoError(t, couchdb.CreateDB(replInstance, replDoctype))
	})

	t.Run("Permissions", func(t *testing.T) {
		assert.NotNil(t, replSharingID)
		assert.NotNil(t, replAccessToken)

		id := replDoctype + "/" + uuidv7()
		createShared(t, id, []string{"111111111"}, replInstance, replSharingID)

		t.Run("WithoutBearerToken", func(t *testing.T) {
			e := httpexpect.Default(t, tsR.URL)

			e.POST("/sharings/"+replSharingID+"/_revs_diff").
				WithHeader("Content-Type", "application/json").
				WithHeader("Accept", "application/json").
				WithBytes([]byte(`{"id": ["1-111111111"]}`)).
				Expect().Status(401)
		})

		t.Run("OK", func(t *testing.T) {
			e := httpexpect.Default(t, tsR.URL)

			e.POST("/sharings/"+replSharingID+"/_revs_diff").
				WithHeader("Content-Type", "application/json").
				WithHeader("Authorization", "Bearer "+replAccessToken).
				WithHeader("Accept", "application/json").
				WithBytes([]byte(`{"id": ["1-111111111"]}`)).
				Expect().Status(200)
		})
	})

	t.Run("RevsDiff", func(t *testing.T) {
		assert.NotEmpty(t, replSharingID)
		assert.NotEmpty(t, replAccessToken)

		sid1 := replDoctype + "/" + uuidv7()
		createShared(t, sid1, []string{"1a", "1a", "1a"}, replInstance, replSharingID)
		sid2 := replDoctype + "/" + uuidv7()
		createShared(t, sid2, []string{"2a", "2a", "2a"}, replInstance, replSharingID)
		sid3 := replDoctype + "/" + uuidv7()
		createShared(t, sid3, []string{"3a", "3a", "3a"}, replInstance, replSharingID)
		sid4 := replDoctype + "/" + uuidv7()
		createShared(t, sid4, []string{"4a", "4a", "4a"}, replInstance, replSharingID)
		sid5 := replDoctype + "/" + uuidv7()
		createShared(t, sid5, []string{"5a", "5a", "5a"}, replInstance, replSharingID)
		sid6 := replDoctype + "/" + uuidv7()

		e := httpexpect.Default(t, tsR.URL)

		obj := e.POST("/sharings/"+replSharingID+"/_revs_diff").
			WithHeader("Authorization", "Bearer "+replAccessToken).
			WithHeader("Accept", "application/json").
			WithJSON(sharing.Changed{
				sid1: []string{"3-1a"},
				sid2: []string{"2-2a"},
				sid3: []string{"5-3b"},
				sid4: []string{"2-4b", "2-4c", "4-4d"},
				sid6: []string{"1-6b"},
			}).
			Expect().Status(200).
			JSON().Object()

		// sid1 is the same on both sides
		obj.NotContainsKey(sid1)

		// sid2 was updated on the target
		obj.NotContainsKey(sid2)

		// sid3 was updated on the source
		obj.Value(sid3).Object().Value("missing").Array().IsEqual([]string{"5-3b"})

		// sid4 is a conflict
		obj.Value(sid4).Object().Value("missing").Array().IsEqual([]string{"2-4b", "2-4c", "4-4d"})

		// sid5 has been created on the target
		obj.NotContainsKey(sid5)

		// sid6 has been created on the source
		obj.Value(sid6).Object().Value("missing").Array().IsEqual([]string{"1-6b"})
	})

	t.Run("BulkDocs", func(t *testing.T) {
		assert.NotEmpty(t, replSharingID)
		assert.NotEmpty(t, replAccessToken)

		id1 := uuidv7()
		sid1 := replDoctype + "/" + id1
		createShared(t, sid1, []string{"aaa", "bbb"}, replInstance, replSharingID)
		id2 := uuidv7()
		sid2 := replDoctype + "/" + id2

		e := httpexpect.Default(t, tsR.URL)

		e.POST("/sharings/"+replSharingID+"/_bulk_docs").
			WithHeader("Authorization", "Bearer "+replAccessToken).
			WithHeader("Accept", "application/json").
			WithJSON(sharing.DocsByDoctype{
				replDoctype: {
					{
						"_id":  id1,
						"_rev": "3-ccc",
						"_revisions": map[string]interface{}{
							"start": 3,
							"ids":   []string{"ccc", "bbb"},
						},
						"this": "is document " + id1 + " at revision 3-ccc",
						"foo":  "bar",
					},
					{
						"_id":  id2,
						"_rev": "3-fff",
						"_revisions": map[string]interface{}{
							"start": 3,
							"ids":   []string{"fff", "eee", "dd"},
						},
						"this": "is document " + id2 + " at revision 3-fff",
						"foo":  "baz",
					},
				},
			}).
			Expect().Status(200)

		assertSharedDoc(t, sid1, "3-ccc", replInstance)
		assertSharedDoc(t, sid2, "3-fff", replInstance)
	})

	t.Run("CreateSharingForUploadFileTest", func(t *testing.T) {
		dirID = uuidv7()
		ruleOne := sharing.Rule{
			Title:    "file one",
			DocType:  "io.cozy.files",
			Selector: "",
			Values:   []string{dirID},
			Add:      "sync",
			Update:   "sync",
			Remove:   "sync",
		}
		s := sharing.Sharing{
			Description: "upload files tests",
			Rules:       []sharing.Rule{ruleOne},
		}
		assert.NoError(t, s.BeOwner(replInstance, ""))

		s.Members = append(s.Members, sharing.Member{
			Status:   sharing.MemberStatusReady,
			Name:     "J. Doe",
			Email:    "j.doe@example.net",
			Instance: "https://j.example.net/",
		})

		s.Credentials = append(s.Credentials, sharing.Credentials{})
		_, err := s.Create(replInstance)
		assert.NoError(t, err)
		fileSharingID = s.SID

		xorKey = sharing.MakeXorKey()
		s.Credentials[0].XorKey = xorKey

		cli, err := sharing.CreateOAuthClient(aliceInstance, &s.Members[0])
		assert.NoError(t, err)
		s.Credentials[0].Client = sharing.ConvertOAuthClient(cli)

		token, err := sharing.CreateAccessToken(aliceInstance, cli, s.SID, permission.ALL)
		assert.NoError(t, err)
		s.Credentials[0].AccessToken = token

		cli2, err := sharing.CreateOAuthClient(replInstance, &s.Members[1])
		assert.NoError(t, err)
		s.Credentials[0].InboundClientID = cli2.ClientID

		token2, err := sharing.CreateAccessToken(replInstance, cli2, s.SID, permission.ALL)
		assert.NoError(t, err)
		fileAccessToken = token2.AccessToken
		assert.NoError(t, couchdb.UpdateDoc(replInstance, &s))
	})

	t.Run("UploadNewFile", func(t *testing.T) {
		e := httpexpect.Default(t, tsR.URL)

		assert.NotEmpty(t, fileSharingID)
		assert.NotEmpty(t, fileAccessToken)

		fileOneID := uuidv7()

		obj := e.PUT("/sharings/"+fileSharingID+"/io.cozy.files/"+fileOneID+"/metadata").
			WithHeader("Authorization", "Bearer "+fileAccessToken).
			WithHeader("Accept", "application/json").
			WithJSON(map[string]interface{}{
				"_id":  fileOneID,
				"_rev": "1-5f9ba207fefdc250e35f7cd866c84cc6",
				"_revisions": map[string]interface{}{
					"start": 1,
					"ids":   []string{"5f9ba207fefdc250e35f7cd866c84cc6"},
				},
				"type":       "file",
				"name":       "hello.txt",
				"created_at": "2018-04-23T18:11:42.343937292+02:00",
				"updated_at": "2018-04-23T18:11:42.343937292+02:00",
				"size":       "6",
				"md5sum":     "WReFt5RgHiErJg4lklY2/Q==",
				"mime":       "text/plain",
				"class":      "text",
				"executable": false,
				"trashed":    false,
				"tags":       []string{},
			}).
			Expect().Status(200).
			JSON().Object()

		key := obj.Value("key").String().NotEmpty().Raw()

		e.PUT("/sharings/"+fileSharingID+"/io.cozy.files/"+key).
			WithHeader("Authorization", "Bearer "+fileAccessToken).
			WithText("world\n"). // Must match the md5sum in the body just above
			Expect().Status(204)
	})

	t.Run("GetFolder", func(t *testing.T) {
		e := httpexpect.Default(t, tsR.URL)

		assert.NotEmpty(t, fileSharingID)
		assert.NotEmpty(t, fileAccessToken)

		fs := replInstance.VFS()
		folder, err := vfs.NewDirDoc(fs, "zorglub", dirID, nil)
		assert.NoError(t, err)
		assert.NoError(t, fs.CreateDir(folder))
		msg := sharing.TrackMessage{
			SharingID: fileSharingID,
			RuleIndex: 0,
			DocType:   consts.Files,
		}
		evt := sharing.TrackEvent{
			Verb: "CREATED",
			Doc: couchdb.JSONDoc{
				Type: consts.Files,
				M: map[string]interface{}{
					"type":   folder.Type,
					"_id":    folder.DocID,
					"_rev":   folder.DocRev,
					"name":   folder.DocName,
					"path":   folder.Fullpath,
					"dir_id": dirID,
				},
			},
		}
		assert.NoError(t, sharing.UpdateShared(replInstance, msg, evt))

		xoredID := sharing.XorID(folder.DocID, xorKey)

		obj := e.GET("/sharings/"+fileSharingID+"/io.cozy.files/"+xoredID).
			WithHeader("Authorization", "Bearer "+fileAccessToken).
			WithHeader("Accept", "application/json").
			Expect().Status(200).
			JSON().Object()

		obj.HasValue("_id", xoredID)
		obj.HasValue("_rev", folder.DocRev)
		obj.HasValue("type", "directory")
		obj.HasValue("name", "zorglub")
		obj.NotContainsKey("dir_id")
		obj.Value("created_at").String().AsDateTime(time.RFC3339)
		obj.Value("updated_at").String().AsDateTime(time.RFC3339)
	})

	t.Run("UpdateSharingMetadata", func(t *testing.T) {
		assert.NotEmpty(t, replSharingID)
		assert.NotEmpty(t, replAccessToken)

		e := httpexpect.Default(t, tsR.URL)

		// Get the current sharing to check its initial description
		var s sharing.Sharing
		require.NoError(t, couchdb.GetDoc(replInstance, consts.Sharings, replSharingID, &s))
		initialDescription := s.Description
		assert.Equal(t, "replicator tests", initialDescription)

		t.Run("WithoutBearerToken", func(t *testing.T) {
			e.PUT("/sharings/"+replSharingID+"/metadata").
				WithHeader("Content-Type", "application/json").
				WithBytes([]byte(`{"description": "Updated description"}`)).
				Expect().Status(401)
		})

		t.Run("WithInvalidSharingID", func(t *testing.T) {
			// Returns 403 because permission check happens before sharing lookup
			e.PUT("/sharings/invalid-sharing-id/metadata").
				WithHeader("Content-Type", "application/json").
				WithHeader("Authorization", "Bearer "+replAccessToken).
				WithBytes([]byte(`{"description": "Updated description"}`)).
				Expect().Status(403)
		})

		t.Run("WithMalformedJSON", func(t *testing.T) {
			// Returns 400 Bad Request for malformed JSON
			e.PUT("/sharings/"+replSharingID+"/metadata").
				WithHeader("Content-Type", "application/json").
				WithHeader("Authorization", "Bearer "+replAccessToken).
				WithBytes([]byte(`{"description": }`)).
				Expect().Status(400)
		})

		t.Run("OK", func(t *testing.T) {
			newDescription := "New replicator test description"

			e.PUT("/sharings/"+replSharingID+"/metadata").
				WithHeader("Content-Type", "application/json").
				WithHeader("Authorization", "Bearer "+replAccessToken).
				WithJSON(map[string]string{
					"description": newDescription,
				}).
				Expect().Status(204)

			// Verify the description was updated
			var updatedSharing sharing.Sharing
			require.NoError(t, couchdb.GetDoc(replInstance, consts.Sharings, replSharingID, &updatedSharing))
			assert.Equal(t, newDescription, updatedSharing.Description)
			require.NotEmpty(t, updatedSharing.Rules)
			assert.Equal(t, "tests", updatedSharing.Rules[0].Title)
		})

		t.Run("WithDrive", func(t *testing.T) {
			rootDir, err := vfs.NewDirDoc(replInstance.VFS(), "Old root name", consts.RootDirID, nil)
			require.NoError(t, err)
			require.NoError(t, replInstance.VFS().CreateDir(rootDir))
			rootID := rootDir.ID()
			driveSharing := sharing.Sharing{
				Drive:       true,
				Description: "Old root name",
				Rules: []sharing.Rule{{
					Title:   "Old root name",
					DocType: consts.Files,
					Values:  []string{rootID},
					Add:     sharing.ActionRuleNone,
					Update:  sharing.ActionRuleNone,
					Remove:  sharing.ActionRuleNone,
				}},
			}
			require.NoError(t, driveSharing.BeOwner(replInstance, ""))
			driveSharing.Members = append(driveSharing.Members, sharing.Member{
				Status:   sharing.MemberStatusReady,
				Name:     "Drive recipient",
				Email:    "drive-recipient@example.net",
				Instance: "https://drive-recipient.example.net/",
			})
			driveSharing.Credentials = append(driveSharing.Credentials, sharing.Credentials{})
			_, err = driveSharing.Create(replInstance)
			require.NoError(t, err)

			cli, err := sharing.CreateOAuthClient(replInstance, &driveSharing.Members[1])
			require.NoError(t, err)
			driveSharing.Credentials[0].Client = sharing.ConvertOAuthClient(cli)
			token, err := sharing.CreateAccessToken(replInstance, cli, driveSharing.SID, permission.ALL)
			require.NoError(t, err)
			driveSharing.Credentials[0].AccessToken = token
			require.NoError(t, couchdb.UpdateDoc(replInstance, &driveSharing))

			// A drive is not replicated, whatever its rules are.
			driveSharing.Rules = append(driveSharing.Rules, sharing.Rule{
				Title: "contacts", DocType: consts.Contacts, Selector: "tag", Values: []string{"x"}, Add: sharing.ActionRulePush,
			})
			require.NoError(t, couchdb.UpdateDoc(replInstance, &driveSharing))
			revisions := echo.Map{"start": 1, "ids": []string{"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}
			for _, doc := range []echo.Map{
				{consts.Contacts: []echo.Map{{"_id": "injected", "_rev": "1-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "_revisions": revisions, "tag": "x"}}},
				{consts.Files: []echo.Map{{"_id": rootID, "_rev": "1-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "_revisions": revisions, "type": "directory"}}},
			} {
				e.POST("/sharings/"+driveSharing.SID+"/_bulk_docs").
					WithHeader("Authorization", "Bearer "+token.AccessToken).
					WithJSON(doc).
					Expect().Status(403)
			}
			var injected couchdb.JSONDoc
			require.Error(t, couchdb.GetDoc(replInstance, consts.Contacts, "injected", &injected))
			for _, path := range []string{"/io.cozy.files/some-file/metadata", "/io.cozy.files/some-key"} {
				e.PUT("/sharings/"+driveSharing.SID+path).
					WithHeader("Authorization", "Bearer "+token.AccessToken).
					WithJSON(echo.Map{"_id": "some-file"}).
					Expect().Status(403)
			}
			e.DELETE("/sharings/"+driveSharing.SID+"/initial").
				WithHeader("Authorization", "Bearer "+token.AccessToken).
				Expect().Status(403)

			newDescription := "New root name"
			e.PUT("/sharings/"+driveSharing.SID+"/metadata").
				WithHeader("Content-Type", "application/json").
				WithHeader("Authorization", "Bearer "+token.AccessToken).
				WithJSON(map[string]string{
					"description": newDescription,
				}).
				Expect().Status(204)

			var updatedSharing sharing.Sharing
			require.NoError(t, couchdb.GetDoc(replInstance, consts.Sharings, driveSharing.SID, &updatedSharing))
			assert.Equal(t, newDescription, updatedSharing.Description)
			require.NotEmpty(t, updatedSharing.Rules)
			assert.Equal(t, newDescription, updatedSharing.Rules[0].Title)
		})

		t.Run("WithSpecialCharacters", func(t *testing.T) {
			specialDesc := "Test quotes and backslashes and emoji"

			e.PUT("/sharings/"+replSharingID+"/metadata").
				WithHeader("Content-Type", "application/json").
				WithHeader("Authorization", "Bearer "+replAccessToken).
				WithJSON(map[string]string{
					"description": specialDesc,
				}).
				Expect().Status(204)

			// Verify the description with special characters was stored correctly
			var updatedSharing sharing.Sharing
			require.NoError(t, couchdb.GetDoc(replInstance, consts.Sharings, replSharingID, &updatedSharing))
			assert.Equal(t, specialDesc, updatedSharing.Description)
		})

		t.Run("WithEmptyDescription", func(t *testing.T) {
			e.PUT("/sharings/"+replSharingID+"/metadata").
				WithHeader("Content-Type", "application/json").
				WithHeader("Authorization", "Bearer "+replAccessToken).
				WithJSON(map[string]string{
					"description": "",
				}).
				Expect().Status(204)

			// Verify empty description is allowed
			var updatedSharing sharing.Sharing
			require.NoError(t, couchdb.GetDoc(replInstance, consts.Sharings, replSharingID, &updatedSharing))
			assert.Equal(t, "", updatedSharing.Description)
		})
	})
}

func uuidv7() string {
	return uuid.Must(uuid.NewV7()).String()
}

func createShared(t *testing.T, sid string, revisions []string, replInstance *instance.Instance, replSharingID string) *sharing.SharedRef {
	rev := fmt.Sprintf("%d-%s", len(revisions), revisions[0])
	parts := strings.SplitN(sid, "/", 2)
	doctype := parts[0]
	id := parts[1]
	start := revision.Generation(rev)
	docs := []map[string]interface{}{
		{
			"_id":  id,
			"_rev": rev,
			"_revisions": map[string]interface{}{
				"start": start,
				"ids":   revisions,
			},
			"this": "is document " + id + " at revision " + rev,
		},
	}
	err := couchdb.BulkForceUpdateDocs(replInstance, doctype, docs)
	assert.NoError(t, err)
	var tree *sharing.RevsTree
	for i, r := range revisions {
		old := tree
		tree = &sharing.RevsTree{
			Rev: fmt.Sprintf("%d-%s", start-i, r),
		}
		if old != nil {
			tree.Branches = []sharing.RevsTree{*old}
		}
	}
	ref := sharing.SharedRef{
		SID:       sid,
		Revisions: tree,
		Infos: map[string]sharing.SharedInfo{
			replSharingID: {Rule: 0},
		},
	}
	err = couchdb.CreateNamedDocWithDB(replInstance, &ref)
	assert.NoError(t, err)
	return &ref
}

func assertSharedDoc(t *testing.T, sid, rev string, replInstance *instance.Instance) {
	parts := strings.SplitN(sid, "/", 2)
	doctype := parts[0]
	id := parts[1]
	var doc couchdb.JSONDoc
	assert.NoError(t, couchdb.GetDoc(replInstance, doctype, id, &doc))
	assert.Equal(t, doc.ID(), id)
	assert.Equal(t, doc.Rev(), rev)
	assert.Equal(t, doc.M["this"], "is document "+id+" at revision "+rev)
}
