package sharings_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime/pprof"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/client"
	"github.com/cozy/cozy-stack/client/request"
	"github.com/cozy/cozy-stack/model/contact"
	"github.com/cozy/cozy-stack/model/driveactivity"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/oauth"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/session"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/assets/dynamic"
	build "github.com/cozy/cozy-stack/pkg/config"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/crypto"
	"github.com/cozy/cozy-stack/pkg/realtime"
	"github.com/cozy/cozy-stack/pkg/shortcut"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/cozy/cozy-stack/web"
	"github.com/cozy/cozy-stack/web/auth"
	"github.com/cozy/cozy-stack/web/data"
	"github.com/cozy/cozy-stack/web/errors"
	"github.com/cozy/cozy-stack/web/files"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/cozy/cozy-stack/web/notes"
	"github.com/cozy/cozy-stack/web/sharings"
	"github.com/cozy/cozy-stack/web/statik"
	"github.com/gavv/httpexpect/v2"
	"github.com/gorilla/websocket"
	"github.com/labstack/echo/v4"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// DriveCreationMethod represents how a shared drive is created in tests.
type DriveCreationMethod string

const (
	// DriveCreationMethodLegacy uses POST /sharings/ with drive:true and manual rules.
	DriveCreationMethodLegacy DriveCreationMethod = "legacy"
	// DriveCreationMethodFromFolder uses POST /sharings/drives with folder_id.
	DriveCreationMethodFromFolder DriveCreationMethod = "from_folder"
)

// RecipientInfo describes a recipient for a shared drive.
type RecipientInfo struct {
	Name     string
	Email    string
	ReadOnly bool
}

// createDirectory creates a directory with the given name in the specified parent directory
// and returns the directory ID.
func createDirectory(t *testing.T, client *httpexpect.Expect, parentDirID, name, token string) string {
	t.Helper()
	dirID := client.POST("/files/"+parentDirID).
		WithQuery("Name", name).
		WithQuery("Type", "directory").
		WithHeader("Authorization", "Bearer "+token).
		Expect().Status(201).
		JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object().Path("$.data.id").String().NotEmpty().Raw()
	require.NotEmpty(t, dirID, "Error creating directory")
	return dirID
}

// createRootDirectory creates a directory with the given name at the root level
// and returns the directory ID.
func createRootDirectory(t *testing.T, client *httpexpect.Expect, name, token string) string {
	return createDirectory(t, client, "", name, token)
}

// createFile creates a file with the given name in the specified parent directory
// and returns the file ID.
func createFile(t *testing.T, client *httpexpect.Expect, parentDirID, name, token string) string {
	return createFileWithMime(t, client, parentDirID, name, token, "text/plain")
}

func createFileWithMime(t *testing.T, client *httpexpect.Expect, parentDirID, name, token, mime string) string {
	t.Helper()
	fileID := client.POST("/files/"+parentDirID).
		WithQuery("Name", name).
		WithQuery("Type", "file").
		WithHeader("Content-Type", mime).
		WithHeader("Content-MD5", "rL0Y20zC+Fzt72VPzMSk2A==").
		WithHeader("Authorization", "Bearer "+token).
		WithBytes([]byte("foo")).
		Expect().Status(201).
		JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object().Path("$.data.id").String().NotEmpty().Raw()
	require.NotEmpty(t, fileID, "Error creation of the file")
	return fileID
}

func createShortcut(t *testing.T, client *httpexpect.Expect, parentDirID, name, token, targetURL string) string {
	t.Helper()

	fileID := client.POST("/files/"+parentDirID).
		WithQuery("Name", name).
		WithQuery("Type", "file").
		WithHeader("Content-Type", "application/octet-stream").
		WithHeader("Authorization", "Bearer "+token).
		WithBytes(shortcut.Generate(targetURL)).
		Expect().Status(http.StatusCreated).
		JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object().Path("$.data.id").String().NotEmpty().Raw()
	require.NotEmpty(t, fileID, "Error creation of the shortcut")
	return fileID
}

// verifyFileMove verifies that a file was moved successfully by checking its attributes.
func verifyFileMove(t *testing.T, inst *instance.Instance, fileID, expectedName, expectedDirID string, expectedContent string) {
	t.Helper()
	fs := inst.VFS()

	fileDoc, err := fs.FileByID(fileID)
	require.NoError(t, err)
	require.Equal(t, expectedName, fileDoc.DocName)
	require.Equal(t, expectedDirID, fileDoc.DirID)
	require.Equal(t, int64(len(expectedContent)), fileDoc.ByteSize)

	fileHandle, err := fs.OpenFile(fileDoc)
	require.NoError(t, err)
	defer fileHandle.Close()

	content, err := io.ReadAll(fileHandle)
	require.NoError(t, err)
	require.Equal(t, expectedContent, string(content))
}

// verifyFileDeleted verifies that a file was fully deleted from the source instance: both the
// CouchDB metadata record and the physical file content in storage. doc must be fetched before
// the deletion so its path is available after the CouchDB record is gone.
func verifyFileDeleted(t *testing.T, inst *instance.Instance, doc *vfs.FileDoc) {
	t.Helper()
	_, err := inst.VFS().FileByID(doc.DocID)
	require.Error(t, err)
	require.True(t, os.IsNotExist(err))

	_, err = inst.VFS().OpenFile(doc)
	require.Error(t, err, "expected physical file to be deleted from storage, but it is still readable")
}

// verifyNodeDeleted verifies that a node (file or directory) was deleted from the source instance.
func verifyNodeDeleted(t *testing.T, inst *instance.Instance, id string) {
	t.Helper()
	if _, err := inst.VFS().FileByID(id); err == nil {
		require.Fail(t, "expected file to be deleted, but it still exists")
	} else if os.IsNotExist(err) {
		return
	}
	if _, err := inst.VFS().DirByID(id); err == nil {
		require.Fail(t, "expected directory to be deleted, but it still exists")
	} else {
		require.True(t, os.IsNotExist(err))
	}
}

// DefaultRecipients returns the default Betty+Dave recipients for tests.
func DefaultRecipients() []RecipientInfo {
	return []RecipientInfo{
		{Name: "Betty", Email: "betty@example.net", ReadOnly: false},
		{Name: "Dave", Email: "dave@example.net", ReadOnly: true},
	}
}

// createSharedDrive creates a shared drive using the specified method.
// If recipients is nil, it uses DefaultRecipients().
// It returns the created sharing ID and the shared root directory ID.
func createSharedDrive(
	t *testing.T,
	method DriveCreationMethod,
	inst *instance.Instance,
	appToken string,
	tsURL string,
	driveName string,
	description string,
	recipients []RecipientInfo,
) (
	sharingID string,
	productID string,
	discovery string,
) {
	t.Helper()

	e := httpexpect.Default(t, tsURL)

	// Use default recipients if none provided
	if recipients == nil {
		recipients = DefaultRecipients()
	}

	// Create contacts and build relationship arrays
	var rwRecipientRefs, roRecipientRefs []string
	for _, r := range recipients {
		c := createContact(t, inst, r.Name, r.Email)
		require.NotNil(t, c)
		ref := `{"id": "` + c.ID() + `", "type": "` + c.DocType() + `"}`
		if r.ReadOnly {
			roRecipientRefs = append(roRecipientRefs, ref)
		} else {
			rwRecipientRefs = append(rwRecipientRefs, ref)
		}
	}

	// Create the directory that will be shared
	productID = e.POST("/files/").
		WithQuery("Name", driveName).
		WithQuery("Type", "directory").
		WithHeader("Authorization", "Bearer "+appToken).
		Expect().Status(201).
		JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object().Path("$.data.id").String().NotEmpty().Raw()

	var obj *httpexpect.Object

	// Build relationships JSON
	rwRecipientsJSON := "[" + strings.Join(rwRecipientRefs, ",") + "]"
	roRecipientsJSON := "[" + strings.Join(roRecipientRefs, ",") + "]"

	switch method {
	case DriveCreationMethodLegacy:
		// Use POST /sharings/ with drive:true and manual rules
		obj = e.POST("/sharings/").
			WithHeader("Authorization", "Bearer "+appToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(`{
				"data": {
					"type": "` + consts.Sharings + `",
					"attributes": {
						"description": "` + description + `",
						"drive": true,
						"rules": [{
							"title": "` + driveName + `",
							"doctype": "` + consts.Files + `",
							"values": ["` + productID + `"]
						}]
					},
					"relationships": {
						"recipients": {
							"data": ` + rwRecipientsJSON + `
						},
						"read_only_recipients": {
							"data": ` + roRecipientsJSON + `
						}
					}
				}
			}`)).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

	case DriveCreationMethodFromFolder:
		// Use POST /sharings/drives with folder_id
		obj = e.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+appToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(`{
				"data": {
					"type": "` + consts.Sharings + `",
					"attributes": {
						"description": "` + description + `",
						"folder_id": "` + productID + `"
					},
					"relationships": {
						"recipients": {
							"data": ` + rwRecipientsJSON + `
						},
						"read_only_recipients": {
							"data": ` + roRecipientsJSON + `
						}
					}
				}
			}`)).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()
	}

	sharingID = obj.Value("data").Object().Value("id").String().NotEmpty().Raw()

	// Extract invitation link
	publicName, _ := inst.SettingsPublicName()
	sentDescription, disco := extractInvitationLink(t, inst, sharingID, publicName, "")
	assert.Equal(t, sentDescription, description)
	assert.Contains(t, disco, "/discovery?state=")
	discovery = disco

	return
}

func createFileRootSharedDrive(
	t *testing.T,
	inst *instance.Instance,
	appToken string,
	tsURL string,
	fileID string,
	description string,
	recipients []RecipientInfo,
) (
	sharingID string,
	discovery string,
) {
	t.Helper()

	e := httpexpect.Default(t, tsURL)

	if recipients == nil {
		recipients = DefaultRecipients()
	}

	var rwRecipientRefs, roRecipientRefs []string
	for _, r := range recipients {
		c := createContact(t, inst, r.Name, r.Email)
		require.NotNil(t, c)
		ref := `{"id": "` + c.ID() + `", "type": "` + c.DocType() + `"}`
		if r.ReadOnly {
			roRecipientRefs = append(roRecipientRefs, ref)
		} else {
			rwRecipientRefs = append(rwRecipientRefs, ref)
		}
	}

	rwRecipientsJSON := "[" + strings.Join(rwRecipientRefs, ",") + "]"
	roRecipientsJSON := "[" + strings.Join(roRecipientRefs, ",") + "]"

	obj := e.POST("/sharings/drives").
		WithHeader("Authorization", "Bearer "+appToken).
		WithHeader("Content-Type", "application/vnd.api+json").
		WithBytes([]byte(`{
			"data": {
				"type": "` + consts.Sharings + `",
				"attributes": {
					"description": "` + description + `",
					"file_id": "` + fileID + `"
				},
				"relationships": {
					"recipients": {
						"data": ` + rwRecipientsJSON + `
					},
					"read_only_recipients": {
						"data": ` + roRecipientsJSON + `
					}
				}
			}
		}`)).
		Expect().Status(201).
		JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object()

	sharingID = obj.Value("data").Object().Value("id").String().NotEmpty().Raw()

	publicName, _ := inst.SettingsPublicName()
	sentDescription, disco := extractInvitationLink(t, inst, sharingID, publicName, "")
	assert.Equal(t, sentDescription, description)
	assert.Contains(t, disco, "/discovery?state=")
	discovery = disco

	return
}

func requireNoDirSharingReference(t *testing.T, inst *instance.Instance, dirID, sharingID string) {
	t.Helper()

	dir, err := inst.VFS().DirByID(dirID)
	require.NoError(t, err)
	require.NotContains(t, dir.ReferencedBy, couchdb.DocReference{
		ID:   sharingID,
		Type: consts.Sharings,
	})
}

func requireNoFileSharingReference(t *testing.T, inst *instance.Instance, fileID, sharingID string) {
	t.Helper()

	file, err := inst.VFS().FileByID(fileID)
	require.NoError(t, err)
	require.NotContains(t, file.ReferencedBy, couchdb.DocReference{
		ID:   sharingID,
		Type: consts.Sharings,
	})
}

func makeAddRecipientsPayload(t *testing.T, sharingID, relationshipName string, contactIDs ...string) []byte {
	t.Helper()

	refs := make([]map[string]interface{}, 0, len(contactIDs))
	for _, contactID := range contactIDs {
		refs = append(refs, map[string]interface{}{
			"id":   contactID,
			"type": consts.Contacts,
		})
	}

	return mustJSON(t, map[string]interface{}{
		"data": map[string]interface{}{
			"type": consts.Sharings,
			"id":   sharingID,
			"relationships": map[string]interface{}{
				relationshipName: map[string]interface{}{
					"data": refs,
				},
			},
		},
	})
}

func createAcceptedSharedDriveForRecipient(
	t *testing.T,
	env *sharedDrivesEnv,
	recipient RecipientInfo,
	recipientInst *instance.Instance,
	recipientURL string,
) string {
	t.Helper()

	sharingID, _, _ := createSharedDrive(
		t,
		DriveCreationMethodLegacy,
		env.acme,
		env.acmeToken,
		env.tsA.URL,
		testify(t, recipient.Name+"_delegated_drive"),
		"Drive for delegated recipient addition tests",
		[]RecipientInfo{recipient},
	)

	acceptSharedDrive(t, env.acme, recipientInst, recipient.Name, env.tsA.URL, recipientURL, sharingID)
	return sharingID
}

func findSharingMemberByEmail(t *testing.T, inst *instance.Instance, sharingID, email string) sharing.Member {
	t.Helper()

	s, err := sharing.FindSharing(inst, sharingID)
	require.NoError(t, err)

	for _, member := range s.Members {
		if member.Email == email {
			return member
		}
	}

	require.FailNowf(t, "member not found", "email %s not found in sharing %s", email, sharingID)
	return sharing.Member{}
}

func findSharingMemberByName(t *testing.T, inst *instance.Instance, sharingID, name string) sharing.Member {
	t.Helper()

	s, err := sharing.FindSharing(inst, sharingID)
	require.NoError(t, err)

	for _, member := range s.Members {
		if member.Name == name {
			return member
		}
	}

	require.FailNowf(t, "member not found", "name %s not found in sharing %s", name, sharingID)
	return sharing.Member{}
}

func sharingInvitationRecipientNames(t *testing.T, inst *instance.Instance, sharingID string) []string {
	t.Helper()

	req := couchdb.AllDocsRequest{}
	var jobs []job.Job
	require.NoError(t, couchdb.GetAllDocs(inst, consts.Jobs, &req, &jobs))

	expectedPath := "/sharings/" + sharingID + "/discovery"
	var names []string
	for _, j := range jobs {
		if j.WorkerType != "sendmail" {
			continue
		}

		var msg map[string]interface{}
		require.NoError(t, json.Unmarshal(j.Message, &msg))
		if msg["template_name"] != "sharing_request" {
			continue
		}
		values, ok := msg["template_values"].(map[string]interface{})
		require.True(t, ok)
		link, ok := values["SharingLink"].(string)
		require.True(t, ok)
		u, err := url.Parse(link)
		require.NoError(t, err)
		if u.Path != expectedPath {
			continue
		}
		require.NotEmpty(t, u.Query().Get("state"))
		name, ok := msg["recipient_name"].(string)
		require.True(t, ok)
		names = append(names, name)
	}
	return names
}

func findSharingMemberIndexByEmail(t *testing.T, inst *instance.Instance, sharingID, email string) int {
	t.Helper()

	s, err := sharing.FindSharing(inst, sharingID)
	require.NoError(t, err)

	for i, member := range s.Members {
		if member.Email == email {
			return i
		}
	}

	require.FailNowf(t, "member not found", "email %s not found in sharing %s", email, sharingID)
	return -1
}

func requireOwnerMemberState(
	t *testing.T,
	owner *instance.Instance,
	sharingID string,
	email string,
	status string,
	readOnly bool,
) {
	t.Helper()

	member := findSharingMemberByEmail(t, owner, sharingID, email)
	require.Equal(t, status, member.Status)
	require.Equal(t, readOnly, member.ReadOnly)
}

type driveAutoAcceptEnv struct {
	ownerInstance     *instance.Instance
	recipientInstance *instance.Instance
	ownerAppToken     string
	ownerURL          string
	recipientURL      string
	eOwner            *httpexpect.Expect
	eRecipient        *httpexpect.Expect
}

func newSharingExpect(t *testing.T, baseURL string) *httpexpect.Expect {
	t.Helper()

	return httpexpect.WithConfig(httpexpect.Config{
		BaseURL:  baseURL,
		Reporter: httpexpect.NewRequireReporter(t),
		Printers: []httpexpect.Printer{httpexpect.NewCompactPrinter(t)},
	})
}

func mergeRouteHandlers(
	base map[string]func(*echo.Group),
	extra map[string]func(*echo.Group),
) map[string]func(*echo.Group) {
	if len(extra) == 0 {
		return base
	}

	routes := make(map[string]func(*echo.Group), len(base)+len(extra))
	for path, handler := range base {
		routes[path] = handler
	}
	for path, handler := range extra {
		routes[path] = handler
	}
	return routes
}

func newDriveOwnerTestServer(
	t *testing.T,
	setupName string,
	email string,
	publicName string,
	render echo.Renderer,
	extraRoutes map[string]func(*echo.Group),
) (*instance.Instance, string, *httptest.Server) {
	t.Helper()

	return newDriveOwnerTestServerWithOptions(
		t,
		setupName,
		&lifecycle.Options{
			Email:      email,
			PublicName: publicName,
		},
		render,
		extraRoutes,
	)
}

func newDriveOwnerTestServerWithOptions(
	t *testing.T,
	setupName string,
	ownerOptions *lifecycle.Options,
	render echo.Renderer,
	extraRoutes map[string]func(*echo.Group),
) (*instance.Instance, string, *httptest.Server) {
	t.Helper()

	setup := testutils.NewSetup(t, setupName)
	options := lifecycle.Options{}
	if ownerOptions != nil {
		options = *ownerOptions
	}
	if options.Email == "" {
		options.Email = "acme@example.net"
	}
	if options.PublicName == "" {
		options.PublicName = "ACME"
	}

	inst := setup.GetTestInstance(&options)
	token := generateAppToken(inst, "drive", consts.Files)

	routes := mergeRouteHandlers(map[string]func(*echo.Group){
		"/auth": func(g *echo.Group) {
			g.Use(middlewares.LoadSession)
			auth.Routes(g)
		},
		"/files": func(g *echo.Group) {
			g.Use(middlewares.LoadSession)
			files.Routes(g)
		},
		"/sharings": func(g *echo.Group) {
			g.Use(middlewares.LoadSession)
			sharings.Routes(g)
		},
	}, extraRoutes)
	ts := setup.GetTestServerMultipleRoutes(routes)
	ts.Config.Handler.(*echo.Echo).Renderer = render
	ts.Config.Handler.(*echo.Echo).HTTPErrorHandler = errors.ErrorHandler
	t.Cleanup(ts.Close)

	return inst, token, ts
}

func newDriveRecipientTestServer(
	t *testing.T,
	setupName string,
	email string,
	publicName string,
	render echo.Renderer,
	extraRoutes map[string]func(*echo.Group),
) (*instance.Instance, string, *httptest.Server) {
	t.Helper()

	setup := testutils.NewSetup(t, setupName)
	inst := setup.GetTestInstance(&lifecycle.Options{
		Email:         email,
		PublicName:    publicName,
		Passphrase:    "MyPassphrase",
		KdfIterations: 5000,
		Key:           "xxx",
	})
	token := generateAppToken(inst, "drive", consts.Files)

	routes := mergeRouteHandlers(map[string]func(*echo.Group){
		"/auth": func(g *echo.Group) {
			g.Use(middlewares.LoadSession)
			auth.Routes(g)
		},
		"/files": func(g *echo.Group) {
			g.Use(middlewares.LoadSession)
			files.Routes(g)
		},
		"/sharings": func(g *echo.Group) {
			g.Use(middlewares.LoadSession)
			sharings.Routes(g)
		},
	}, extraRoutes)
	ts := setup.GetTestServerMultipleRoutes(routes)
	// Invitations address the recipient by its test server URL.
	inst.DomainAliases = append(inst.DomainAliases, ts.Listener.Addr().String())
	ts.Config.Handler.(*echo.Echo).Renderer = render
	ts.Config.Handler.(*echo.Echo).HTTPErrorHandler = errors.ErrorHandler
	t.Cleanup(ts.Close)

	return inst, token, ts
}

func setupDriveAutoAcceptEnv(t *testing.T, ownerAnswerDelay time.Duration) *driveAutoAcceptEnv {
	t.Helper()

	config.UseTestFile(t)
	build.BuildMode = build.ModeDev
	cfg := config.GetConfig()
	cfg.Assets = "../../assets"
	_ = web.LoadSupportedLocales()
	testutils.NeedCouchdb(t)
	render, _ := statik.NewDirRenderer("../../assets")
	middlewares.BuildTemplates()

	require.NoError(t, dynamic.InitDynamicAssetFS(config.FsURL().String()), "Could not init dynamic FS")

	prevContexts := cfg.Contexts
	cfg.Contexts = map[string]interface{}{
		config.DefaultInstanceContext: map[string]interface{}{
			"sharing": map[string]interface{}{
				"auto_accept_trusted": true,
				// 127.0.0.1 as the tests give the URL of the server to the sender
				"trusted_domains": []interface{}{"cozy.local", "example.com", "127.0.0.1"},
			},
		},
	}
	t.Cleanup(func() {
		cfg.Contexts = prevContexts
	})

	testName := strings.ReplaceAll(t.Name(), "/", "_")
	ownerInstance, ownerAppToken, tsOwner := newDriveOwnerTestServer(
		t,
		testName+"_owner",
		"owner@example.com",
		"Owner",
		render,
		map[string]func(*echo.Group){
			"/sharings": func(g *echo.Group) {
				if ownerAnswerDelay > 0 {
					g.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
						return func(c echo.Context) error {
							if c.Request().Method == http.MethodPost && strings.HasSuffix(c.Request().URL.Path, "/answer") {
								time.Sleep(ownerAnswerDelay)
							}
							return next(c)
						}
					})
				}
				sharings.Routes(g)
			},
		},
	)

	recipientInstance, _, tsRecipient := newDriveRecipientTestServer(
		t,
		testName+"_recipient",
		"recipient@example.com",
		"Recipient",
		render,
		nil,
	)

	return &driveAutoAcceptEnv{
		ownerInstance:     ownerInstance,
		recipientInstance: recipientInstance,
		ownerAppToken:     ownerAppToken,
		ownerURL:          tsOwner.URL,
		recipientURL:      tsRecipient.URL,
		eOwner:            newSharingExpect(t, tsOwner.URL),
		eRecipient:        newSharingExpect(t, tsRecipient.URL),
	}
}

func createDirectRecipientDriveSharing(
	t *testing.T,
	ownerInstance *instance.Instance,
	eOwner *httpexpect.Expect,
	ownerAppToken string,
	recipientName string,
	recipientEmail string,
	recipientURL string,
	driveName string,
	description string,
) string {
	t.Helper()

	sharedDirID := createRootDirectory(t, eOwner, driveName, ownerAppToken)
	recipientContact := createContact(t, ownerInstance, recipientName, recipientEmail)
	recipientContact.M["cozy"] = []interface{}{
		map[string]interface{}{"url": recipientURL, "primary": true},
	}
	require.NoError(t, couchdb.UpdateDoc(ownerInstance, recipientContact))

	payload := fmt.Sprintf(`{
		"data": {
			"type": "%s",
			"attributes": {
				"description": "%s",
				"drive": true,
				"rules": [{
					"title": "%s",
					"doctype": "%s",
					"values": ["%s"]
				}]
			},
			"relationships": {
				"recipients": {
					"data": [{
						"id": "%s",
						"type": "%s"
					}]
				}
			}
		}
	}`, consts.Sharings, description, driveName, consts.Files, sharedDirID, recipientContact.ID(), recipientContact.DocType())

	return eOwner.POST("/sharings/").
		WithHeader("Authorization", "Bearer "+ownerAppToken).
		WithHeader("Content-Type", "application/vnd.api+json").
		WithBytes([]byte(payload)).
		Expect().
		Status(http.StatusCreated).
		JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object().
		Path("$.data.id").String().NotEmpty().Raw()
}

func loginSharingRecipient(t *testing.T, eRecipient *httpexpect.Expect) string {
	t.Helper()

	token := eRecipient.GET("/auth/login").
		Expect().Status(http.StatusOK).
		Cookie("_csrf").Value().NotEmpty().Raw()
	eRecipient.POST("/auth/login").
		WithCookie("_csrf", token).
		WithFormField("passphrase", "MyPassphrase").
		WithFormField("csrf_token", token).
		WithRedirectPolicy(httpexpect.DontFollowRedirects).
		Expect().Status(http.StatusSeeOther).
		Header("Location").Contains("home")
	return token
}

func prepareSharingAuthorizeLink(
	t *testing.T,
	ownerInstance *instance.Instance,
	recipientName string,
	sharingID string,
	eOwner *httpexpect.Expect,
	recipientURL string,
) string {
	t.Helper()

	ownerPublicName, _ := ownerInstance.SettingsPublicName()
	_, discoveryLink := extractInvitationLink(t, ownerInstance, sharingID, ownerPublicName, recipientName)
	return submitSharingDiscovery(t, eOwner, discoveryLink, recipientURL)
}

func submitSharingDiscovery(
	t *testing.T,
	eOwner *httpexpect.Expect,
	discoveryLink string,
	recipientURL string,
) string {
	t.Helper()

	discoveryURL, err := url.Parse(discoveryLink)
	require.NoError(t, err)
	state := discoveryURL.Query().Get("state")
	require.NotEmpty(t, state)

	eOwner.GET(discoveryURL.Path).
		WithQuery("state", state).
		Expect().Status(http.StatusOK).
		HasContentType("text/html", "utf-8").
		Body().
		Contains("Connect to your Twake").
		Contains(`<input type="hidden" name="state" value="` + state)

	redirectHeader := eOwner.POST(discoveryURL.Path).
		WithFormField("state", state).
		WithFormField("slug", recipientURL).
		WithRedirectPolicy(httpexpect.DontFollowRedirects).
		Expect().Status(http.StatusFound).Header("Location")

	redirectHeader.Contains(recipientURL)
	redirectHeader.Contains("/auth/authorize/sharing")
	return redirectHeader.NotEmpty().Raw()
}

func assertSharedDriveRedirectLocation(t *testing.T, location, sharingID string) {
	t.Helper()

	u, err := url.Parse(location)
	require.NoError(t, err)

	folderPrefix := "/shareddrive/" + sharingID + "/"
	filePrefix := "/sharings/shareddrive/" + sharingID + "/file/"
	switch {
	case strings.HasPrefix(u.Fragment, folderPrefix):
		require.NotEmpty(t, strings.TrimPrefix(u.Fragment, folderPrefix), "folder redirect should include a root folder id")
	case strings.HasPrefix(u.Fragment, filePrefix):
		require.NotEmpty(t, strings.TrimPrefix(u.Fragment, filePrefix), "file redirect should include a root file id")
	default:
		require.Failf(
			t,
			"unexpected shared drive redirect",
			"expected Location %q fragment to start with %q or %q",
			location,
			folderPrefix,
			filePrefix,
		)
	}
}

func assertInvalidSharingUnavailableErrorPage(t *testing.T, body *httpexpect.String) {
	t.Helper()

	body.Contains("This item is no longer available")
	body.Contains("The file or folder was deleted or your access was removed.")
	body.Contains("Contact the owner for more information.")
	body.NotContains("unexpected error")
	body.NotContains("Sorry, an unexpected error occurred.")
	body.NotContains("Unqualified error")
	body.NotContains("sharing was not found or has been revoked")
	body.NotContains(`"error":`)
	body.NotContains(`{"error"`)
}

func submitSharingAuthorize(
	t *testing.T,
	eRecipient *httpexpect.Expect,
	authorizeLink string,
	sharingID string,
	csrfToken string,
) {
	t.Helper()

	authorizeURL, err := url.Parse(authorizeLink)
	require.NoError(t, err)
	state := authorizeURL.Query().Get("state")
	require.NotEmpty(t, state)

	location := eRecipient.POST(authorizeURL.Path).
		WithFormField("sharing_id", sharingID).
		WithFormField("state", state).
		WithFormField("csrf_token", csrfToken).
		WithFormField("synchronize", true).
		WithRedirectPolicy(httpexpect.DontFollowRedirects).
		Expect().Status(http.StatusSeeOther).
		Header("Location").
		Raw()
	assertSharedDriveRedirectLocation(t, location, sharingID)
}

func openSharingAuthorize(
	t *testing.T,
	eRecipient *httpexpect.Expect,
	authorizeLink string,
	sharingID string,
) {
	t.Helper()

	authorizeURL, err := url.Parse(authorizeLink)
	require.NoError(t, err)
	state := authorizeURL.Query().Get("state")
	require.NotEmpty(t, state)

	location := eRecipient.GET(authorizeURL.Path).
		WithQuery("sharing_id", sharingID).
		WithQuery("state", state).
		WithRedirectPolicy(httpexpect.DontFollowRedirects).
		Expect().
		Status(http.StatusSeeOther).
		Header("Location").
		Raw()
	assertSharedDriveRedirectLocation(t, location, sharingID)
}

func waitForSharingOnRecipient(t *testing.T, recipientInstance *instance.Instance, sharingID string) *sharing.Sharing {
	t.Helper()

	var recipientSharing *sharing.Sharing
	require.Eventually(t, func() bool {
		var err error
		recipientSharing, err = sharing.FindSharing(recipientInstance, sharingID)
		return err == nil
	}, 10*time.Second, 250*time.Millisecond, "Drive sharing request not created on recipient side")
	return recipientSharing
}

func waitForSharingOnRecipientWithOwnerURL(t *testing.T, recipientInstance *instance.Instance, sharingID string, ownerURL string) *sharing.Sharing {
	t.Helper()

	var recipientSharing *sharing.Sharing
	require.Eventually(t, func() bool {
		s, err := sharing.FindSharing(recipientInstance, sharingID)
		if err != nil || len(s.Members) == 0 {
			return false
		}
		s.Members[0].Instance = ownerURL
		if err := couchdb.UpdateDoc(recipientInstance, s); err != nil {
			return false
		}
		recipientSharing = s
		return true
	}, 10*time.Second, 25*time.Millisecond, "Drive sharing request not created on recipient side")
	return recipientSharing
}

func hasAutoAcceptJobForSharing(recipientInstance *instance.Instance, sharingID string) bool {
	req := couchdb.AllDocsRequest{}
	var jobs []job.Job
	if err := couchdb.GetAllDocs(recipientInstance, consts.Jobs, &req, &jobs); err != nil {
		return false
	}
	for _, j := range jobs {
		if j.WorkerType == "share-autoaccept" && bytes.Contains(j.Message, []byte(sharingID)) {
			return true
		}
	}
	return false
}

func waitForAutoAcceptJobForSharing(t *testing.T, recipientInstance *instance.Instance, sharingID string) {
	t.Helper()

	require.Eventually(t, func() bool {
		return hasAutoAcceptJobForSharing(recipientInstance, sharingID)
	}, 5*time.Second, 25*time.Millisecond, "Auto-accept job was not created for the sharing")
}

func assertNoAutoAcceptJobForSharing(t *testing.T, recipientInstance *instance.Instance, sharingID string) {
	t.Helper()

	require.Never(t, func() bool {
		return hasAutoAcceptJobForSharing(recipientInstance, sharingID)
	}, 500*time.Millisecond, 25*time.Millisecond, "Auto-accept job should not be created for interactive sharing")
}

func waitForDriveSharingReadyOnOwner(
	t *testing.T,
	eOwner *httpexpect.Expect,
	ownerAppToken string,
	sharingID string,
) {
	t.Helper()

	require.Eventually(t, func() bool {
		ownerSharing := eOwner.GET("/sharings/"+sharingID).
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			Expect().
			Status(http.StatusOK).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		attrs := ownerSharing.Value("data").Object().Value("attributes").Object()
		members := attrs.Value("members").Array()
		if members.Length().Raw() < 2 {
			return false
		}
		return attrs.Value("active").Boolean().Raw() &&
			members.Value(1).Object().Value("status").String().Raw() == sharing.MemberStatusReady
	}, 10*time.Second, 250*time.Millisecond, "Drive sharing did not become active on owner side")
}

func waitForDriveSharingActiveOnRecipient(t *testing.T, recipientInstance *instance.Instance, sharingID string) {
	t.Helper()

	require.Eventually(t, func() bool {
		recipientSharing, err := sharing.FindSharing(recipientInstance, sharingID)
		return err == nil && recipientSharing.Active
	}, 10*time.Second, 250*time.Millisecond, "Drive sharing did not become active on recipient side")
}

// requireSameDriveCredentials checks that the owner kept the credentials of
// the answer that the recipient saved.
func requireSameDriveCredentials(t *testing.T, ownerInstance *instance.Instance, recipientSharing *sharing.Sharing) {
	t.Helper()

	ownerSharing, err := sharing.FindSharing(ownerInstance, recipientSharing.SID)
	require.NoError(t, err)
	ownerClientIDs := make([]string, 0, len(ownerSharing.Credentials))
	for _, c := range ownerSharing.Credentials {
		if c.Client != nil {
			ownerClientIDs = append(ownerClientIDs, c.Client.ClientID)
		}
	}
	require.Contains(t, ownerClientIDs, recipientSharing.Credentials[0].InboundClientID,
		"owner and recipient must keep the credentials of the same answer")
}

// acceptSharedDrive performs the acceptance flow on the recipient side.
// It extracts the discovery link for the specific recipient and completes the acceptance flow.
func acceptSharedDrive(
	t *testing.T,
	ownerInstance *instance.Instance,
	recipientInstance *instance.Instance,
	recipientName string,
	tsAURL string,
	tsRecipientURL string,
	sharingID string,
) {
	t.Helper()
	eA := newSharingExpect(t, tsAURL)
	eR := newSharingExpect(t, tsRecipientURL)

	token := loginSharingRecipient(t, eR)
	authorizeLink := prepareSharingAuthorizeLink(t, ownerInstance, recipientName, sharingID, eA, tsRecipientURL)

	// Ensure the owner instance URL is set for this specific sharing
	FakeOwnerInstanceForSharing(t, recipientInstance, tsAURL, sharingID)
	submitSharingAuthorize(t, eR, authorizeLink, sharingID, token)
}

// acceptSharedDriveForBetty is kept for convenience and delegates to acceptSharedDrive.
func acceptSharedDriveForBetty(
	t *testing.T,
	ownerInstance *instance.Instance,
	bettyInstance *instance.Instance,
	tsAURL string,
	tsBURL string,
	sharingID string,
) {
	acceptSharedDrive(t, ownerInstance, bettyInstance, "Betty", tsAURL, tsBURL, sharingID)
}

func mockAcmeClient(uA *url.URL) func(u *url.URL, bearer string) *client.Client {
	return func(u *url.URL, bearer string) *client.Client {
		tr := &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, uA.Host)
			},
		}
		c := &client.Client{
			Scheme:    uA.Scheme,
			Addr:      uA.Host,
			Domain:    u.Hostname(),
			Transport: tr,
		}
		if bearer != "" {
			c.Authorizer = &request.BearerAuthorizer{Token: bearer}
		}
		return c
	}
}

// runCoreSharedDrivesTests runs core shared drive tests with a specific creation method.
func runCoreSharedDrivesTests(t *testing.T, method DriveCreationMethod) {
	var sharingID, productID, meetingsID, checklistID string

	config.UseTestFile(t)
	build.BuildMode = build.ModeDev
	cfg := config.GetConfig()
	cfg.Assets = "../../assets"
	cfg.Contexts = map[string]interface{}{
		config.DefaultInstanceContext: map[string]interface{}{
			"sharing": map[string]interface{}{
				"auto_accept_trusted_contacts": true,
				"auto_accept_trusted":          true,
				"trusted_domains":              []interface{}{"cozy.local", "example.com"},
			},
		},
	}
	_ = web.LoadSupportedLocales()
	testutils.NeedCouchdb(t)
	render, _ := statik.NewDirRenderer("../../assets")
	middlewares.BuildTemplates()

	// Prepare the owner instance - replace "/" with "_" for valid domain names
	testName := strings.ReplaceAll(t.Name(), "/", "_")
	ownerSetup := testutils.NewSetup(t, testName+"_owner")
	ownerInstance := ownerSetup.GetTestInstance(&lifecycle.Options{
		Email:      "owner@example.net",
		PublicName: "Owner",
	})
	ownerAppToken := generateAppToken(ownerInstance, "drive", "io.cozy.files")
	tsOwner := ownerSetup.GetTestServerMultipleRoutes(map[string]func(*echo.Group){
		"/data":     data.Routes,
		"/files":    files.Routes,
		"/notes":    notes.Routes,
		"/sharings": sharings.Routes,
	})
	tsOwner.Config.Handler.(*echo.Echo).Renderer = render
	tsOwner.Config.Handler.(*echo.Echo).HTTPErrorHandler = errors.ErrorHandler
	t.Cleanup(tsOwner.Close)

	// Prepare Betty's instance (recipient)
	bettySetup := testutils.NewSetup(t, testName+"_betty")
	bettyInstance := bettySetup.GetTestInstance(&lifecycle.Options{
		Email:         "betty@example.net",
		PublicName:    "Betty",
		Passphrase:    "MyPassphrase",
		KdfIterations: 5000,
		Key:           "xxx",
	})
	bettyAppToken := generateAppToken(bettyInstance, "drive", consts.Files)
	tsBetty := bettySetup.GetTestServerMultipleRoutes(map[string]func(*echo.Group){
		"/auth": func(g *echo.Group) {
			g.Use(middlewares.LoadSession)
			auth.Routes(g)
		},
		"/files":    files.Routes,
		"/sharings": sharings.Routes,
	})
	tsBetty.Config.Handler.(*echo.Echo).Renderer = render
	tsBetty.Config.Handler.(*echo.Echo).HTTPErrorHandler = errors.ErrorHandler
	t.Cleanup(tsBetty.Close)

	require.NoError(t, dynamic.InitDynamicAssetFS(config.FsURL().String()), "Could not init dynamic FS")

	eOwner := httpexpect.Default(t, tsOwner.URL)
	eBetty := httpexpect.Default(t, tsBetty.URL)

	t.Run("CreateSharedDrive", func(t *testing.T) {
		sid, dirID, _ := createSharedDrive(t, method, ownerInstance, ownerAppToken, tsOwner.URL, "Product team", "Drive for the product team", nil)
		sharingID, productID = sid, dirID

		// Create additional files for subsequent tests
		meetingsID = createDirectory(t, eOwner, productID, "Meetings", ownerAppToken)
		checklistID = createFile(t, eOwner, meetingsID, "Checklist.txt", ownerAppToken)
	})

	t.Run("ListSharedDrives", func(t *testing.T) {
		obj := eOwner.GET("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		data := obj.Value("data").Array()
		data.Length().IsEqual(1)

		sharingObj := data.Value(0).Object()
		sharingObj.Value("type").IsEqual("io.cozy.sharings")
		sharingObj.Value("id").String().NotEmpty()

		attrs := sharingObj.Value("attributes").Object()
		attrs.Value("description").IsEqual("Drive for the product team")
		attrs.Value("app_slug").IsEqual("drive")
		attrs.Value("owner").IsEqual(true)
		attrs.Value("drive").IsEqual(true)
		attrs.NotContainsKey("org_drive")

		members := attrs.Value("members").Array()
		members.Length().IsEqual(3)

		owner := members.Value(0).Object()
		owner.Value("status").IsEqual("owner")
		owner.Value("public_name").IsEqual("Owner")

		rules := attrs.Value("rules").Array()
		rules.Length().IsEqual(1)
		rule := rules.Value(0).Object()
		rule.Value("title").IsEqual("Product team")
		rule.Value("doctype").IsEqual("io.cozy.files")
		rule.Value("values").Array().Value(0).IsEqual(productID)
	})

	t.Run("AcceptSharedDrive", func(t *testing.T) {
		acceptSharedDrive(t, ownerInstance, bettyInstance, "Betty", tsOwner.URL, tsBetty.URL, sharingID)

		// Verify that owner's contact was created and marked as trusted on Betty's side
		var s sharing.Sharing
		require.NoError(t, couchdb.GetDoc(bettyInstance, consts.Sharings, sharingID, &s))
		require.NotEmpty(t, s.Members[0].Email, "Owner should have an email")

		ownerContact, err := contact.FindByEmail(bettyInstance, s.Members[0].Email)
		require.NoError(t, err, "Owner's contact should exist on Betty's instance after accepting")
		require.True(t, ownerContact.IsTrusted(), "Owner's contact should be marked as trusted on Betty's side after she accepted the sharing")
	})

	t.Run("OwnerSeesRecipientReadyStatus", func(t *testing.T) {
		recipientObj := eBetty.GET("/sharings/"+sharingID).
			WithHeader("Authorization", "Bearer "+bettyAppToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		recipientAttrs := recipientObj.Value("data").Object().Value("attributes").Object()
		recipientMembers := recipientAttrs.Value("members").Array()
		recipientMembers.Length().IsEqual(3)
		recipientMembers.Value(1).Object().Value("email").IsEqual("betty@example.net")
		recipientMembers.Value(1).Object().Value("status").IsEqual("ready")

		ownerObj := eOwner.GET("/sharings/"+sharingID).
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		ownerAttrs := ownerObj.Value("data").Object().Value("attributes").Object()
		ownerMembers := ownerAttrs.Value("members").Array()
		ownerMembers.Length().IsEqual(3)
		ownerMembers.Value(1).Object().Value("email").IsEqual("betty@example.net")
		ownerMembers.Value(1).Object().Value("status").IsEqual("ready")
	})

	t.Run("AccessDirOrFile", func(t *testing.T) {
		t.Run("HEAD", func(t *testing.T) {
			// HEAD request on non-existing file should return 404
			eBetty.HEAD("/sharings/drives/"+sharingID+"/nonexistent").
				WithHeader("Authorization", "Bearer "+bettyAppToken).
				Expect().Status(404)

			// HEAD request on directory should return 200
			eBetty.HEAD("/sharings/drives/"+sharingID+"/"+productID).
				WithHeader("Authorization", "Bearer "+bettyAppToken).
				Expect().Status(200)

			// HEAD request on file should return 200
			eBetty.HEAD("/sharings/drives/"+sharingID+"/"+meetingsID).
				WithHeader("Authorization", "Bearer "+bettyAppToken).
				Expect().Status(200)

			// HEAD request without authentication should fail
			eBetty.HEAD("/sharings/drives/" + sharingID + "/" + checklistID).
				Expect().Status(401)

			// HEAD request with wrong sharing ID should fail
			eBetty.HEAD("/sharings/drives/wrong-id/"+checklistID).
				WithHeader("Authorization", "Bearer "+bettyAppToken).
				Expect().Status(404)
		})

		t.Run("GET", func(t *testing.T) {
			// GET request on non-existing file should return 404
			eBetty.GET("/sharings/drives/"+sharingID+"/nonexistent").
				WithHeader("Authorization", "Bearer "+bettyAppToken).
				Expect().Status(404)

			// GET request on directory should return 200 and directory data
			obj := eBetty.GET("/sharings/drives/"+sharingID+"/"+meetingsID).
				WithHeader("Authorization", "Bearer "+bettyAppToken).
				Expect().Status(200).
				JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
				Object()

			data := obj.Value("data").Object()
			data.Value("type").String().IsEqual("io.cozy.files")
			data.Value("id").String().IsEqual(meetingsID)
			attrs := data.Value("attributes").Object()
			attrs.Value("type").String().IsEqual("directory")
			attrs.Value("name").String().IsEqual("Meetings")
			attrs.Value("path").String().IsEqual("/Product team/Meetings")
			attrs.Value("driveId").String().IsEqual(sharingID)

			contents := data.Path("$.relationships.contents.data").Array()
			contents.Length().IsEqual(1)
			fileRef := contents.Value(0).Object()
			fileRef.Value("type").String().IsEqual("io.cozy.files")
			fileRef.Value("id").String().IsEqual(checklistID)

			// GET request on file should return 200 and file data
			obj = eBetty.GET("/sharings/drives/"+sharingID+"/"+checklistID).
				WithHeader("Authorization", "Bearer "+bettyAppToken).
				Expect().Status(200).
				JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
				Object()

			data = obj.Value("data").Object()
			data.Value("type").String().IsEqual("io.cozy.files")
			data.Value("id").String().IsEqual(checklistID)
			attrs = data.Value("attributes").Object()
			attrs.Value("type").String().IsEqual("file")
			attrs.Value("name").String().IsEqual("Checklist.txt")
			attrs.Value("mime").String().IsEqual("text/plain")
			attrs.Value("size").String().IsEqual("3")

			// GET request without authentication should fail
			eBetty.GET("/sharings/drives/" + sharingID + "/" + meetingsID).
				Expect().Status(401)

			// GET request with wrong sharing ID should fail
			eBetty.GET("/sharings/drives/wrong-id/"+meetingsID).
				WithHeader("Authorization", "Bearer "+bettyAppToken).
				Expect().Status(404)
		})
	})

	t.Run("GetEffectiveRecipients", func(t *testing.T) {
		// A recipient gets the members list through the proxy: the
		// resolution happens on the owner instance.
		obj := eBetty.GET("/sharings/drives/"+sharingID+"/recipients/"+meetingsID).
			WithHeader("Authorization", "Bearer "+bettyAppToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		obj.Path("$.meta.file_id").String().IsEqual(meetingsID)
		data := obj.Value("data").Array()
		found := false
		for _, v := range data.Iter() {
			attrs := v.Object().Value("attributes").Object()
			if attrs.Value("email").String().Raw() == "betty@example.net" {
				found = true
			}
		}
		require.True(t, found, "betty should be in the recipients list")
	})

	t.Run("InactiveOnTheOwnerIsForbidden", func(t *testing.T) {
		// Betty's copy points to the owner's domain, so that the request
		// takes the same stack shortcut instead of the HTTP proxy.
		bettySharing, err := sharing.FindSharing(bettyInstance, sharingID)
		require.NoError(t, err)
		ownerURL := bettySharing.Members[0].Instance
		bettySharing.Members[0].Instance = "http://" + ownerInstance.Domain
		require.NoError(t, couchdb.UpdateDoc(bettyInstance, bettySharing))
		t.Cleanup(func() {
			bettySharing.Members[0].Instance = ownerURL
			_ = couchdb.UpdateDoc(bettyInstance, bettySharing)
		})
		eBetty.GET("/sharings/drives/"+sharingID+"/"+meetingsID).
			WithHeader("Authorization", "Bearer "+bettyAppToken).
			Expect().Status(200)

		s, err := sharing.FindSharing(ownerInstance, sharingID)
		require.NoError(t, err)
		s.Active = false
		require.NoError(t, couchdb.UpdateDoc(ownerInstance, s))
		t.Cleanup(func() {
			s.Active = true
			_ = couchdb.UpdateDoc(ownerInstance, s)
		})

		eBetty.GET("/sharings/drives/"+sharingID+"/"+meetingsID).
			WithHeader("Authorization", "Bearer "+bettyAppToken).
			Expect().Status(403)
	})

	t.Run("ProvisionedDriveIsLocked", func(t *testing.T) {
		s, err := sharing.FindSharing(ownerInstance, sharingID)
		require.NoError(t, err)
		s.Reference = &sharing.Reference{Source: "twake-space", ID: "space-1", Revision: 1}
		require.NoError(t, couchdb.UpdateDoc(ownerInstance, s))
		t.Cleanup(func() {
			s.Reference = nil
			_ = couchdb.UpdateDoc(ownerInstance, s)
		})
		rename := func(id, name string) []byte {
			return []byte(`{"data": {"type": "io.cozy.files", "id": "` + id + `", "attributes": {"name": "` + name + `"}}}`)
		}

		eOwner.DELETE("/files/"+productID).
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			Expect().Status(403)
		eOwner.DELETE("/files/trash/"+productID).
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			Expect().Status(403)
		eOwner.PATCH("/files/"+productID).
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes(rename(productID, "Renamed")).
			Expect().Status(403)
		eBetty.PATCH("/sharings/drives/"+sharingID+"/"+productID).
			WithHeader("Authorization", "Bearer "+bettyAppToken).
			WithHeader("Content-Type", "application/json").
			WithBytes(rename(productID, "Renamed")).
			Expect().Status(403)
		eOwner.PATCH("/sharings/"+sharingID).
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(`{"data": {"type": "io.cozy.sharings", "attributes": {"description": "Renamed"}}}`)).
			Expect().Status(403)
		eOwner.DELETE("/sharings/"+sharingID+"/recipients").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			Expect().Status(403)

		// The reference to the sharing is what locks the root: a token limited
		// to this folder must not remove it.
		dir, err := ownerInstance.VFS().DirByID(productID)
		require.NoError(t, err)
		album := couchdb.DocReference{Type: consts.PhotosAlbums, ID: "album"}
		incomplete := couchdb.DocReference{Type: consts.Sharings}
		deleted := couchdb.DocReference{Type: consts.Sharings, ID: "deleted-sharing"}
		dir.AddReferencedBy(album, incomplete, deleted)
		require.NoError(t, couchdb.UpdateDoc(ownerInstance, dir))
		dirToken, err := ownerInstance.CreateShareCode("link", "")
		require.NoError(t, err)
		rules := permission.Set{permission.Rule{Type: consts.Files, Verbs: permission.ALL, Values: []string{productID}}}
		_, err = permission.CreateShareSet(ownerInstance, nil, "", map[string]string{"link": dirToken}, nil,
			permission.Permission{Permissions: rules}, nil, true)
		require.NoError(t, err)
		for _, token := range []string{ownerAppToken, dirToken} {
			eOwner.DELETE("/files/"+productID+"/relationships/referenced_by").
				WithHeader("Authorization", "Bearer "+token).
				WithJSON(echo.Map{"data": []couchdb.DocReference{s.DocReference()}}).
				Expect().Status(403)
		}
		eOwner.DELETE("/data/"+consts.Sharings+"/"+sharingID+"/relationships/references").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithJSON(echo.Map{"data": []couchdb.DocReference{{Type: consts.Files, ID: productID}}}).
			Expect().Status(403)
		eOwner.DELETE("/files/"+productID+"/relationships/referenced_by").
			WithHeader("Authorization", "Bearer "+dirToken).
			WithJSON(echo.Map{"data": []couchdb.DocReference{album, incomplete, deleted}}).
			Expect().Status(200)

		// Only the stack can put this reference, on a folder or on a file.
		other, err := vfs.Mkdir(ownerInstance.VFS(), "/Not the root "+sharingID, nil)
		require.NoError(t, err)
		otherFile := createFile(t, eOwner, other.ID(), "with-ref.txt", ownerAppToken)
		for _, id := range []string{other.ID(), otherFile} {
			eOwner.POST("/files/"+id+"/relationships/referenced_by").
				WithHeader("Authorization", "Bearer "+ownerAppToken).
				WithJSON(echo.Map{"data": []couchdb.DocReference{s.DocReference()}}).
				Expect().Status(403)
		}
		eOwner.POST("/data/"+consts.Sharings+"/"+sharingID+"/relationships/references").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithJSON(echo.Map{"data": []couchdb.DocReference{{Type: consts.Files, ID: otherFile}}}).
			Expect().Status(403)
		// A folder that has it anyway is locked, as trashing it would revoke the
		// drive, but the reference can be removed from it.
		other.AddReferencedBy(s.DocReference(), incomplete)
		require.NoError(t, couchdb.UpdateDoc(ownerInstance, other))
		eOwner.DELETE("/files/"+other.ID()).
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			Expect().Status(403)
		eOwner.DELETE("/files/"+other.ID()+"/relationships/referenced_by").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithJSON(echo.Map{"data": []couchdb.DocReference{s.DocReference(), incomplete}}).
			Expect().Status(200)
		eOwner.DELETE("/files/"+other.ID()).
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			Expect().Status(200)

		dir, err = ownerInstance.VFS().DirByID(productID)
		require.NoError(t, err)
		require.Equal(t, "/Product team", dir.Fullpath)
		require.Equal(t, []couchdb.DocReference{s.DocReference()}, dir.ReferencedBy)
		s, err = sharing.FindSharing(ownerInstance, sharingID)
		require.NoError(t, err)
		require.True(t, s.Active)
		require.Equal(t, "Drive for the product team", s.Description)

		// The content of the drive is not locked.
		eOwner.PATCH("/files/"+meetingsID).
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes(rename(meetingsID, "Meetings 2026")).
			Expect().Status(200)
	})

	t.Run("MemberChangesOpenAnActivityWindow", func(t *testing.T) {
		opt, err := redis.ParseURL("redis://localhost:6379/15")
		require.NoError(t, err)
		previous := config.GetConfig().SessionStorage
		config.GetConfig().SessionStorage = redis.NewClient(opt)
		t.Cleanup(func() { config.GetConfig().SessionStorage = previous })

		s, err := sharing.FindSharing(ownerInstance, sharingID)
		require.NoError(t, err)
		s.Reference = &sharing.Reference{Source: "twake-space", ID: "space-1", Revision: 1, Ready: true, Activity: true}
		require.NoError(t, couchdb.UpdateDoc(ownerInstance, s))
		t.Cleanup(func() {
			s.Reference = nil
			_ = couchdb.UpdateDoc(ownerInstance, s)
		})

		eBetty.POST("/sharings/drives/"+sharingID+"/"+meetingsID).
			WithQuery("Name", "Minutes.txt").
			WithQuery("Type", "file").
			WithHeader("Content-Type", "text/plain").
			WithHeader("Authorization", "Bearer "+bettyAppToken).
			WithBytes([]byte("foo")).
			Expect().Status(201)

		triggers, err := job.System().GetAllTriggers(ownerInstance)
		require.NoError(t, err)
		var windows int
		for _, trigger := range triggers {
			infos := trigger.Infos()
			if infos.WorkerType != driveactivity.WorkerFlush {
				continue
			}
			var msg driveactivity.FlushMessage
			require.NoError(t, infos.Message.Unmarshal(&msg))
			if msg.SharingID == sharingID {
				windows++
				require.NoError(t, job.System().DeleteTrigger(ownerInstance, infos.TID))
			}
		}
		assert.Equal(t, 1, windows)
	})
}

// TestCoreSharedDrivesWithBothMethods runs core shared drive tests with both
// the legacy API (POST /sharings/ with drive:true) and the new API
// (POST /sharings/drives with folder_id).
func TestCoreSharedDrivesWithBothMethods(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	methods := []DriveCreationMethod{
		DriveCreationMethodLegacy,
		DriveCreationMethodFromFolder,
	}

	for _, method := range methods {
		t.Run(string(method), func(t *testing.T) {
			runCoreSharedDrivesTests(t, method)
		})
	}
}

func TestCreateDriveFromFolder(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	build.BuildMode = build.ModeDev
	config.GetConfig().Assets = "../../assets"
	_ = web.LoadSupportedLocales()
	testutils.NeedCouchdb(t)
	render, _ := statik.NewDirRenderer("../../assets")
	middlewares.BuildTemplates()

	// Setup test instance
	setup := testutils.NewSetup(t, t.Name()+"_owner")
	ownerInstance := setup.GetTestInstance(&lifecycle.Options{
		Email:      "owner@example.net",
		PublicName: "Owner",
	})
	ownerAppToken := generateAppToken(ownerInstance, "drive", consts.Files)
	// The session makes a session-bound app token stand for a person.
	ownerSession, err := session.New(ownerInstance, session.LongRun, "")
	require.NoError(t, err)
	tsOwner := setup.GetTestServerMultipleRoutes(map[string]func(*echo.Group){
		"/files":    files.Routes,
		"/notes":    notes.Routes,
		"/sharings": sharings.Routes,
	}, func(r *echo.Echo) *echo.Echo {
		r.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
			return func(c echo.Context) error {
				c.Set("session", ownerSession)
				return next(c)
			}
		})
		return r
	})
	tsOwner.Config.Handler.(*echo.Echo).Renderer = render
	tsOwner.Config.Handler.(*echo.Echo).HTTPErrorHandler = errors.ErrorHandler
	t.Cleanup(tsOwner.Close)

	require.NoError(t, dynamic.InitDynamicAssetFS(config.FsURL().String()), "Could not init dynamic FS")

	eOwner := httpexpect.Default(t, tsOwner.URL)

	t.Run("CreateDriveFromUnsharedFolder", func(t *testing.T) {
		// Create a directory
		dirID := createRootDirectory(t, eOwner, "ProjectDocs", ownerAppToken)

		// Create a contact for the recipient
		recipientContact := createContact(t, ownerInstance, "Alice", "alice@example.net")

		// Create shared drive from that folder using the new endpoint
		obj := eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"description": "Project Documents",
						"folder_id": "%s"
					},
					"relationships": {
						"recipients": {
							"data": [{"id": "%s", "type": "%s"}]
						}
					}
				}
			}`, consts.Sharings, dirID, recipientContact.ID(), recipientContact.DocType()))).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		// Verify sharing was created with correct attributes
		data := obj.Value("data").Object()
		data.Value("id").String().NotEmpty()
		attrs := data.Value("attributes").Object()
		attrs.Value("drive").Boolean().IsTrue()
		attrs.NotContainsKey("org_drive")
		attrs.Value("description").String().IsEqual("Project Documents")

		// Verify the rule was created correctly
		rules := attrs.Value("rules").Array()
		rules.Length().IsEqual(1)
		rule := rules.Value(0).Object()
		rule.Value("title").String().IsEqual("ProjectDocs")
		rule.Value("doctype").String().IsEqual(consts.Files)
		rule.Value("values").Array().Value(0).String().IsEqual(dirID)
	})

	t.Run("CreateDriveByNameWithoutPermissionLeavesNoFolder", func(t *testing.T) {
		tokens := map[string]string{
			"NoTokenDrive":       "",
			"ContactsTokenDrive": generateAppToken(ownerInstance, "contacts-only", consts.Contacts),
			"GetPostTokenDrive":  generateAppToken(ownerInstance, "files-get-post", consts.Files, permission.GET, permission.POST),
		}
		for name, token := range tokens {
			body := []byte(fmt.Sprintf(`{"data": {"type": "%s", "attributes": {"name": "%s"}}}`, consts.Sharings, name))
			req := eOwner.POST("/sharings/drives").
				WithHeader("Content-Type", "application/vnd.api+json").
				WithBytes(body)
			if token != "" {
				req = req.WithHeader("Authorization", "Bearer "+token)
			}
			req.Expect().Status(http.StatusForbidden)

			_, err := ownerInstance.VFS().DirByPath("/" + name)
			require.ErrorIs(t, err, os.ErrNotExist, name)
		}
	})

	t.Run("CreateDriveWithoutRecipients", func(t *testing.T) {
		// Create a directory
		dirID := createRootDirectory(t, eOwner, "NoRecipientsFolder", ownerAppToken)

		// Create shared drive without recipients (should succeed)
		obj := eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"description": "Drive without recipients",
						"folder_id": "%s"
					}
				}
			}`, consts.Sharings, dirID))).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		// Verify sharing was created
		data := obj.Value("data").Object()
		data.Value("id").String().NotEmpty()
		attrs := data.Value("attributes").Object()
		attrs.Value("drive").Boolean().IsTrue()
		attrs.NotContainsKey("org_drive")
	})

	t.Run("CreateDriveFromName", func(t *testing.T) {
		recipientContact := createContact(t, ownerInstance, "Eve", "eve@example.net")

		obj := eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"name": "BrandNewDrive"
					},
					"relationships": {
						"recipients": {
							"data": [{"id": "%s", "type": "%s"}]
						}
					}
				}
			}`, consts.Sharings, recipientContact.ID(), recipientContact.DocType()))).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		data := obj.Value("data").Object()
		attrs := data.Value("attributes").Object()
		attrs.Value("drive").Boolean().IsTrue()
		attrs.Value("description").String().IsEqual("BrandNewDrive")

		rules := attrs.Value("rules").Array()
		rules.Length().IsEqual(1)
		rule := rules.Value(0).Object()
		rule.Value("title").String().IsEqual("BrandNewDrive")
		createdDirID := rule.Value("values").Array().Value(0).String().NotEmpty().Raw()

		createdDir, err := ownerInstance.VFS().DirByID(createdDirID)
		require.NoError(t, err)
		require.Equal(t, consts.RootDirID, createdDir.DirID)
	})

	t.Run("CreateDriveFromNameRecordsTheFolderInRecents", func(t *testing.T) {
		testutils.WithFlag(t, ownerInstance, "drive.recents.enabled", true)

		dirID := eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerInstance.BuildAppToken("drive", ownerSession.ID())).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(`{"data": {"type": "` + consts.Sharings + `", "attributes": {"name": "RecentDrive"}}}`)).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.data.attributes.rules[0].values[0]").String().NotEmpty().Raw()

		row := testutils.FindRecentsRow(t, ownerInstance, dirID)
		require.NotNil(t, row)
		assert.Equal(t, "RecentDrive", row.Name)
		assert.NotEmpty(t, row.LastEditedAt)
	})

	t.Run("FailOnMissingFolderIDFileIDAndName", func(t *testing.T) {
		resp := eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"description": "No folder ID"
					}
				}
			}`, consts.Sharings))).
			Expect().Status(400)

		resp.JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.errors[0].detail").String().
			Contains("folder_id, file_id or name is required")
	})

	t.Run("FailOnBothFolderIDAndName", func(t *testing.T) {
		dirID := createRootDirectory(t, eOwner, "AmbiguousDriveFolder", ownerAppToken)

		resp := eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"folder_id": "%s",
						"name": "AmbiguousDrive"
					}
				}
			}`, consts.Sharings, dirID))).
			Expect().Status(400)

		resp.JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.errors[0].detail").String().
			Contains("mutually exclusive")
	})

	t.Run("FailOnBothFolderIDAndFileID", func(t *testing.T) {
		dirID := createRootDirectory(t, eOwner, "AmbiguousFileDriveFolder", ownerAppToken)
		fileID := createFile(t, eOwner, "", "AmbiguousFileDrive.txt", ownerAppToken)

		resp := eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"folder_id": "%s",
						"file_id": "%s"
					}
				}
			}`, consts.Sharings, dirID, fileID))).
			Expect().Status(400)

		resp.JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.errors[0].detail").String().
			Contains("mutually exclusive")
	})

	t.Run("FailOnDuplicateNameInSharedDrives", func(t *testing.T) {
		eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"name": "DuplicateNamedDrive"
					}
				}
			}`, consts.Sharings))).
			Expect().Status(201)

		eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"name": "DuplicateNamedDrive"
					}
				}
			}`, consts.Sharings))).
			Expect().Status(409).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.errors[0].detail").String().NotContains("/")
	})

	t.Run("FailOnInvalidName", func(t *testing.T) {
		for _, name := range []string{"..", ".", "a/b"} {
			eOwner.POST("/sharings/drives").
				WithHeader("Authorization", "Bearer "+ownerAppToken).
				WithHeader("Content-Type", "application/vnd.api+json").
				WithBytes([]byte(`{"data": {"type": "` + consts.Sharings + `", "attributes": {"name": "` + name + `"}}}`)).
				Expect().Status(422).
				JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
				Object().Path("$.errors[0].source.parameter").IsEqual("name")
		}
	})

	t.Run("FailOnNonexistentFolder", func(t *testing.T) {
		eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"folder_id": "nonexistent-folder-id"
					}
				}
			}`, consts.Sharings))).
			Expect().Status(404)
	})

	t.Run("FailOnNonexistentFile", func(t *testing.T) {
		eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"file_id": "nonexistent-file-id"
					}
				}
			}`, consts.Sharings))).
			Expect().Status(404)
	})

	t.Run("AllowOnFileWithFolderID", func(t *testing.T) {
		fileID := createFile(t, eOwner, "", "test.txt", ownerAppToken)

		eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"folder_id": "%s"
					}
				}
			}`, consts.Sharings, fileID))).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().
			Path("$.data.attributes.drive_root_type").String().IsEqual("file")
	})

	t.Run("FollowTheTitleOfANote", func(t *testing.T) {
		noteID := createNote(t, eOwner, "/notes", "", "", ownerAppToken)
		sharingID := eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"file_id": "%s"
					}
				}
			}`, consts.Sharings, noteID))).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.data.id").String().NotEmpty().Raw()

		eOwner.PUT("/notes/"+noteID+"/title").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(`{"data": {"type": "io.cozy.notes.documents", "attributes": {"sessionID": "1", "title": "Renamed"}}}`)).
			Expect().Status(200)
		// The notes app asks for it when the note is closed.
		eOwner.POST("/notes/"+noteID+"/sync").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			Expect().Status(204)

		require.Eventually(t, func() bool {
			s, err := sharing.FindSharing(ownerInstance, sharingID)
			return err == nil && s.Description == "Renamed.cozy-note" &&
				s.Rules[0].Title == "Renamed.cozy-note"
		}, 5*time.Second, 50*time.Millisecond)
	})

	t.Run("AllowOnDirectoryWithFileID", func(t *testing.T) {
		dirID := createRootDirectory(t, eOwner, "NotAFileDriveRoot", ownerAppToken)

		eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"file_id": "%s"
					}
				}
			}`, consts.Sharings, dirID))).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().
			Path("$.data.attributes.drive_root_type").String().IsEqual("directory")
	})

	t.Run("FailOnSystemFolder", func(t *testing.T) {
		// Try to share the root directory
		resp := eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
			"data": {
					"type": "%s",
					"attributes": {
						"folder_id": "%s"
					}
				}
			}`, consts.Sharings, consts.RootDirID))).
			Expect().Status(400)

		// Verify error message
		resp.JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.errors[0].detail").String().
			Contains("Cannot share system folder")

		// Try to share the trash directory
		resp = eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
			"data": {
					"type": "%s",
					"attributes": {
						"folder_id": "%s"
					}
				}
			}`, consts.Sharings, consts.TrashDirID))).
			Expect().Status(400)

		// Verify error message
		resp.JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.errors[0].detail").String().
			Contains("Cannot share system folder")

		// The legacy container follows the same sharing rules as other folders.
		legacyDir, err := vfs.NewDirDocWithPath("Legacy drives", consts.RootDirID, "/", nil)
		require.NoError(t, err)
		legacyDir.DocID = consts.SharedDrivesDirID
		require.NoError(t, ownerInstance.VFS().CreateDir(legacyDir))
		eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
			"data": {
					"type": "%s",
					"attributes": {
						"folder_id": "%s"
					}
				}
			}`, consts.Sharings, consts.SharedDrivesDirID))).
			Expect().Status(201)
	})

	t.Run("FailOnAlreadySharedFolder", func(t *testing.T) {
		// Create a directory and share it first
		dirID := createRootDirectory(t, eOwner, "AlreadyShared", ownerAppToken)

		recipientContact := createContact(t, ownerInstance, "Bob", "bob@example.net")

		// Create first sharing
		eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"folder_id": "%s"
					},
					"relationships": {
						"recipients": {
							"data": [{"id": "%s", "type": "%s"}]
						}
					}
				}
			}`, consts.Sharings, dirID, recipientContact.ID(), recipientContact.DocType()))).
			Expect().Status(201)

		// Try to create another drive from the same folder
		resp := eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"folder_id": "%s"
					}
				}
			}`, consts.Sharings, dirID))).
			Expect().Status(409)

		// Verify error message
		resp.JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.errors[0].detail").String().
			Contains("already has an existing sharing")
	})

	t.Run("SucceedOnFolderInsideSharing", func(t *testing.T) {
		// Create a parent directory and share it
		parentID := createRootDirectory(t, eOwner, "ParentShared", ownerAppToken)

		// Create a subdirectory inside
		childID := createDirectory(t, eOwner, parentID, "ChildFolder", ownerAppToken)

		recipientContact := createContact(t, ownerInstance, "Carol", "carol@example.net")

		// Share the parent
		eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"folder_id": "%s"
					},
					"relationships": {
						"recipients": {
							"data": [{"id": "%s", "type": "%s"}]
						}
					}
				}
			}`, consts.Sharings, parentID, recipientContact.ID(), recipientContact.DocType()))).
			Expect().Status(201)

		// Share the child folder as an additive nested sharing
		obj := eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"folder_id": "%s"
					}
				}
			}`, consts.Sharings, childID))).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		data := obj.Value("data").Object()
		data.Value("id").String().NotEmpty()
		attrs := data.Value("attributes").Object()
		attrs.Value("drive").Boolean().IsTrue()
		// The child sharing is created as an additive sharing
		attrs.Value("access_mode").String().IsEqual("additive")

		// No inherited parent members: only the owner
		attrs.Value("members").Array().Length().IsEqual(1)

		// referenced_by is added to the child folder root
		dir, _, err := ownerInstance.VFS().DirOrFileByID(childID)
		require.NoError(t, err)
		require.NotNil(t, dir)
		var hasSharingRef bool
		for _, ref := range dir.ReferencedBy {
			if ref.Type == consts.Sharings {
				hasSharingRef = true
				break
			}
		}
		require.True(t, hasSharingRef, "child folder root must be referenced by the new sharing")
	})

	t.Run("FailOnAlreadySharedFile", func(t *testing.T) {
		fileID := createFile(t, eOwner, "", "AlreadySharedFile.txt", ownerAppToken)

		eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"file_id": "%s"
					}
				}
			}`, consts.Sharings, fileID))).
			Expect().Status(201)

		resp := eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"file_id": "%s"
					}
				}
			}`, consts.Sharings, fileID))).
			Expect().Status(409)

		resp.JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.errors[0].detail").String().
			Contains("already has an existing sharing")
	})

	t.Run("SucceedOnFileInsideSharedFolder", func(t *testing.T) {
		parentID := createRootDirectory(t, eOwner, "ParentSharedForFile", ownerAppToken)
		fileID := createFile(t, eOwner, parentID, "NestedDriveFile.txt", ownerAppToken)

		recipientContact := createContact(t, ownerInstance, "Eve", "eve@example.net")

		eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"folder_id": "%s"
					},
					"relationships": {
						"recipients": {
							"data": [{"id": "%s", "type": "%s"}]
						}
					}
				}
			}`, consts.Sharings, parentID, recipientContact.ID(), recipientContact.DocType()))).
			Expect().Status(201)

		obj := eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"file_id": "%s"
					}
				}
			}`, consts.Sharings, fileID))).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		attrs := obj.Value("data").Object().Value("attributes").Object()
		attrs.Value("drive").Boolean().IsTrue()
		attrs.Value("access_mode").String().IsEqual("additive")
		// No inherited parent members: only the owner
		attrs.Value("members").Array().Length().IsEqual(1)

		// referenced_by is added to the file root
		_, file, err := ownerInstance.VFS().DirOrFileByID(fileID)
		require.NoError(t, err)
		require.NotNil(t, file)
		var hasSharingRef bool
		for _, ref := range file.ReferencedBy {
			if ref.Type == consts.Sharings {
				hasSharingRef = true
				break
			}
		}
		require.True(t, hasSharingRef, "file root must be referenced by the new sharing")
	})

	t.Run("SucceedOnFolderContainingSharedChild", func(t *testing.T) {
		// Create a parent directory
		parentID := createRootDirectory(t, eOwner, "ParentWithSharedChild", ownerAppToken)

		// Create a subdirectory inside
		childID := createDirectory(t, eOwner, parentID, "SharedChildFolder", ownerAppToken)

		recipientContact := createContact(t, ownerInstance, "Dan", "dan@example.net")

		// Share the child folder first
		eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"folder_id": "%s"
					},
					"relationships": {
						"recipients": {
							"data": [{"id": "%s", "type": "%s"}]
						}
					}
				}
			}`, consts.Sharings, childID, recipientContact.ID(), recipientContact.DocType()))).
			Expect().Status(201)

		// Share the parent folder as an additive nested sharing
		obj := eOwner.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+ownerAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"folder_id": "%s"
					}
				}
			}`, consts.Sharings, parentID))).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		attrs := obj.Value("data").Object().Value("attributes").Object()
		attrs.Value("drive").Boolean().IsTrue()
		attrs.Value("access_mode").String().IsEqual("additive")
		// No inherited child members: only the owner
		attrs.Value("members").Array().Length().IsEqual(1)

		// The pre-existing child sharing's referenced_by on the child folder
		// remains intact.
		dir, _, err := ownerInstance.VFS().DirOrFileByID(childID)
		require.NoError(t, err)
		require.NotNil(t, dir)
		var hasSharingRef bool
		for _, ref := range dir.ReferencedBy {
			if ref.Type == consts.Sharings {
				hasSharingRef = true
				break
			}
		}
		require.True(t, hasSharingRef, "child folder must keep its sharing reference")
	})

	// In the two FailOn*ReadOnlyShared subtests, the local instance is the
	// read-only *recipient* of the parent sharing; the sharing's owner is a
	// fictional external instance (Alice) that never serves requests. The
	// aliases below name that role explicitly.
	// TODO: when the shared sub-folder features land, switch these tests to
	// the multi-instance env of drives_permissions_test.go (real recipient
	// instance, real invitation flow).
	eRecipient := eOwner
	recipientInstance := ownerInstance
	recipientAppToken := ownerAppToken

	// makeReadOnlyParentSharing builds an active additive sharing on parentID
	// where the local instance is a read-only recipient (not the owner).
	makeReadOnlyParentSharing := func(parentID string) {
		t.Helper()
		now := time.Now()
		s := &sharing.Sharing{
			Active:        true,
			Owner:         false,
			Drive:         true,
			DriveRootType: sharing.DriveRootTypeDirectory,
			AppSlug:       "test",
			AccessMode:    sharing.AccessModeAdditive,
			Members: []sharing.Member{
				{
					Status:   sharing.MemberStatusOwner,
					Name:     "Alice",
					Email:    "alice@cozy.tools",
					Instance: "https://owner.cozy.tools",
				},
				{
					Status:   sharing.MemberStatusReady,
					Name:     recipientInstance.Domain,
					Instance: "https://" + recipientInstance.Domain,
					ReadOnly: true,
				},
			},
			Rules: []sharing.Rule{
				{
					Title:   "test",
					DocType: consts.Files,
					Values:  []string{parentID},
				},
			},
			CreatedAt: now,
			UpdatedAt: now,
		}
		require.NoError(t, couchdb.CreateDoc(recipientInstance, s))
		require.NoError(t, s.AddReferenceForSharing(recipientInstance, &s.Rules[0]))
	}

	t.Run("FailOnFolderInsideReadOnlyShared", func(t *testing.T) {
		parentID := createRootDirectory(t, eRecipient, "ReadOnlySharedParent", recipientAppToken)
		childID := createDirectory(t, eRecipient, parentID, "ChildFolder", recipientAppToken)

		makeReadOnlyParentSharing(parentID)

		resp := eRecipient.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+recipientAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"folder_id": "%s"
					}
				}
			}`, consts.Sharings, childID))).
			Expect().Status(403)

		resp.JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.errors[0].detail").String().
			Contains("without write access")
	})

	t.Run("FailOnFileInsideReadOnlyShared", func(t *testing.T) {
		parentID := createRootDirectory(t, eRecipient, "ReadOnlySharedParentForFile", recipientAppToken)
		fileID := createFile(t, eRecipient, parentID, "NestedFile.txt", recipientAppToken)

		makeReadOnlyParentSharing(parentID)

		resp := eRecipient.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+recipientAppToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"folder_id": "%s"
					}
				}
			}`, consts.Sharings, fileID))).
			Expect().Status(403)

		resp.JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.errors[0].detail").String().
			Contains("without write access")
	})
}

func TestDriveAutoAcceptTrusted(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupDriveAutoAcceptEnv(t, 0)
	sharingID := createDirectRecipientDriveSharing(
		t,
		env.ownerInstance,
		env.eOwner,
		env.ownerAppToken,
		"Recipient",
		"recipient@example.com",
		env.recipientURL,
		"Shared Drive",
		"Auto-accept test drive",
	)

	waitForSharingOnRecipientWithOwnerURL(t, env.recipientInstance, sharingID, env.ownerURL)
	waitForAutoAcceptJobForSharing(t, env.recipientInstance, sharingID)
	waitForDriveSharingReadyOnOwner(t, env.eOwner, env.ownerAppToken, sharingID)
	waitForDriveSharingActiveOnRecipient(t, env.recipientInstance, sharingID)

	loginSharingRecipient(t, env.eRecipient)
	recipientSharing, err := sharing.FindSharing(env.recipientInstance, sharingID)
	require.NoError(t, err)
	require.NotEmpty(t, recipientSharing.Credentials)
	state := recipientSharing.Credentials[0].State
	require.NotEmpty(t, state)

	location := env.eRecipient.GET("/auth/authorize/sharing").
		WithQuery("sharing_id", sharingID).
		WithQuery("state", state).
		WithRedirectPolicy(httpexpect.DontFollowRedirects).
		Expect().
		Status(http.StatusSeeOther).
		Header("Location").
		Raw()
	assertSharedDriveRedirectLocation(t, location, sharingID)
}

// sameOrganizationDrive returns a drive whose recipient is on the owner's
// stack and in its organization, once the batch has accepted it.
func sameOrganizationDrive(t *testing.T) (*driveAutoAcceptEnv, string) {
	t.Helper()
	env := setupDriveAutoAcceptEnv(t, 0)
	config.GetConfig().Contexts[config.DefaultInstanceContext] = map[string]interface{}{
		"common_contacts": true,
		"sharing": map[string]interface{}{
			"auto_accept_trusted":          true,
			"auto_accept_trusted_contacts": true,
			"trusted_domains":              []string{},
		},
	}
	for inst, serverURL := range map[*instance.Instance]string{
		env.ownerInstance: env.ownerURL, env.recipientInstance: env.recipientURL,
	} {
		u, err := url.Parse(serverURL)
		require.NoError(t, err)
		inst.OrgID = "org-one"
		inst.DomainAliases = append(inst.DomainAliases, u.Host)
		require.NoError(t, instance.Update(inst))
		inst.WithContextualDomain(u.Host)
	}

	sharingID := createDirectRecipientDriveSharing(
		t,
		env.ownerInstance,
		env.eOwner,
		env.ownerAppToken,
		"Recipient",
		"recipient@example.com",
		env.recipientURL,
		"Shared Drive",
		"Same organization auto-accept test drive",
	)

	// The recipient is on the owner's stack: the batch accepts it, with no
	// auto-accept job (ADR 014).
	waitForDriveSharingReadyOnOwner(t, env.eOwner, env.ownerAppToken, sharingID)
	waitForDriveSharingActiveOnRecipient(t, env.recipientInstance, sharingID)
	require.False(t, hasAutoAcceptJobForSharing(env.recipientInstance, sharingID))
	// The batch clears its mark on the owner after both sides are ready: a
	// test that writes the owner's sharing must not race with it.
	require.Eventually(t, func() bool {
		s, err := sharing.FindSharing(env.ownerInstance, sharingID)
		return err == nil && !s.Credentials[0].BatchPending
	}, 10*time.Second, 50*time.Millisecond, "the batch did not end on the owner")
	return env, sharingID
}

func TestDriveAutoAcceptSameOrganizationWithPort(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env, sharingID := sameOrganizationDrive(t)

	recipientSharing, err := sharing.FindSharing(env.recipientInstance, sharingID)
	require.NoError(t, err)
	require.Equal(t, env.ownerURL, recipientSharing.Members[0].Instance)
	require.NotEmpty(t, recipientSharing.Credentials)
	require.NotEmpty(t, recipientSharing.Credentials[0].InboundClientID)
	require.NotNil(t, recipientSharing.Credentials[0].AccessToken)
	require.NotEmpty(t, recipientSharing.Credentials[0].DriveToken)
	require.NotEmpty(t, recipientSharing.ShortcutID)

	loginSharingRecipient(t, env.eRecipient)
	openSharingAuthorize(t, env.eRecipient,
		env.recipientInstance.PageURL("/auth/authorize/sharing", url.Values{
			"state": {recipientSharing.Credentials[0].State},
		}), sharingID)

	contacts, err := contact.FindAllByEmail(env.recipientInstance, "owner@example.com")
	require.ErrorIs(t, err, contact.ErrNotFound)
	require.Empty(t, contacts)
}

func TestDriveBatchFinishesAMemberSavedOnTheOwner(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env, sharingID := sameOrganizationDrive(t)
	owner, recipient := env.ownerInstance, env.recipientInstance
	first, err := sharing.FindSharing(owner, sharingID)
	require.NoError(t, err)
	before, err := sharing.FindSharing(recipient, sharingID)
	require.NoError(t, err)

	// A run that stopped after the owner saved the answer: the recipient has
	// only the request, and the owner still has the mark.
	stopped := *before
	stopped.Active = false
	stopped.Credentials = []sharing.Credentials{{State: before.Credentials[0].State, DriveToken: before.Credentials[0].DriveToken}}
	require.NoError(t, couchdb.UpdateDoc(recipient, &stopped))
	first.Credentials[0].BatchPending = true
	require.NoError(t, couchdb.UpdateDoc(owner, first))

	msg := sharing.BatchAcceptMessage{SharingID: sharingID}
	require.NoError(t, sharing.AcceptLocalMembers(context.Background(), owner, msg))

	again, err := sharing.FindSharing(owner, sharingID)
	require.NoError(t, err)
	after, err := sharing.FindSharing(recipient, sharingID)
	require.NoError(t, err)
	assert.False(t, again.Credentials[0].BatchPending)
	assert.True(t, after.Active)
	assert.Equal(t, before.ShortcutID, after.ShortcutID)
	// New clients on both sides, each held by the other side
	assert.NotEqual(t, first.Credentials[0].InboundClientID, again.Credentials[0].InboundClientID)
	assert.NotEqual(t, before.Credentials[0].InboundClientID, after.Credentials[0].InboundClientID)
	assert.Equal(t, again.Credentials[0].Client.ClientID, after.Credentials[0].InboundClientID)
	assert.Equal(t, after.Credentials[0].Client.ClientID, again.Credentials[0].InboundClientID)
	assert.Empty(t, again.Credentials[0].PreviousInboundClientIDs)
	// and the old ones deleted
	_, err = oauth.FindClient(owner, first.Credentials[0].InboundClientID)
	assert.True(t, couchdb.IsNotFoundError(err), "old client on the owner: %v", err)
	_, err = oauth.FindClient(recipient, before.Credentials[0].InboundClientID)
	assert.True(t, couchdb.IsNotFoundError(err), "old client on the recipient: %v", err)
	assert.False(t, hasAutoAcceptJobForSharing(recipient, sharingID))
}

func TestCheckSharingsSharedDriveE2E(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupDriveAutoAcceptEnv(t, 0)
	sharingID := createDirectRecipientDriveSharing(
		t,
		env.ownerInstance,
		env.eOwner,
		env.ownerAppToken,
		"Recipient",
		"recipient@example.com",
		env.recipientURL,
		"Shared Drive",
		"Auto-accept check sharings test drive",
	)

	waitForSharingOnRecipientWithOwnerURL(t, env.recipientInstance, sharingID, env.ownerURL)
	waitForAutoAcceptJobForSharing(t, env.recipientInstance, sharingID)
	waitForDriveSharingReadyOnOwner(t, env.eOwner, env.ownerAppToken, sharingID)
	waitForDriveSharingActiveOnRecipient(t, env.recipientInstance, sharingID)

	checks, err := sharing.CheckSharings(env.ownerInstance, false)
	require.NoError(t, err)
	assert.Empty(t, checks, "CheckSharings must not report any inconsistency for active shared drive")

	checksFast, err := sharing.CheckSharings(env.ownerInstance, true)
	require.NoError(t, err)
	assert.Empty(t, checksFast, "CheckSharings fast mode must not report any inconsistency")
}

func TestRevokedSharedDriveInvitationAuthorizeShowsErrorPage(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eOwner, eRecipient, _ := env.createClients(t)
	sharingID := createDirectRecipientDriveSharing(
		t,
		env.acme,
		eOwner,
		env.acmeToken,
		"Betty revoked",
		"betty@example.net",
		env.tsB.URL,
		"Revoked invitation drive",
		"Revoked invitation drive",
	)

	recipientSharing := waitForSharingOnRecipient(t, env.betty, sharingID)
	require.NotEmpty(t, recipientSharing.Credentials)
	state := recipientSharing.Credentials[0].State
	require.NotEmpty(t, state)

	csrfToken := loginSharingRecipient(t, eRecipient)
	eOwner.DELETE("/sharings/"+sharingID+"/recipients/1").
		WithHeader("Authorization", "Bearer "+env.acmeToken).
		Expect().Status(http.StatusNoContent)

	require.Eventually(t, func() bool {
		revokedSharing, err := sharing.FindSharing(env.betty, sharingID)
		return err == nil &&
			len(revokedSharing.Credentials) == 0 &&
			len(revokedSharing.Members) > 1 &&
			revokedSharing.Members[1].Status == sharing.MemberStatusRevoked
	}, 5*time.Second, 100*time.Millisecond, "recipient sharing should be marked as revoked")

	FakeOwnerInstanceForSharing(t, env.betty, env.tsA.URL, sharingID)
	body := eRecipient.GET("/auth/authorize/sharing").
		WithQuery("sharing_id", sharingID).
		WithQuery("state", state).
		Expect().
		Status(http.StatusBadRequest).
		HasContentType("text/html", "utf-8").
		Body()
	assertInvalidSharingUnavailableErrorPage(t, body)
	_, err := env.betty.VFS().FileByPath("/Revoked invitation drive.url")
	require.Error(t, err, "the shortcut of a revoked drive must not be recreated")

	body = eRecipient.POST("/auth/authorize/sharing").
		WithFormField("sharing_id", sharingID).
		WithFormField("state", state).
		WithFormField("csrf_token", csrfToken).
		Expect().
		Status(http.StatusBadRequest).
		HasContentType("text/html", "utf-8").
		Body()
	assertInvalidSharingUnavailableErrorPage(t, body)
}

func TestInvalidSharingDiscoveryShowsErrorPage(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eOwner, _, _ := env.createClients(t)

	body := eOwner.GET("/sharings/missing-sharing/discovery").
		WithQuery("state", "missing-state").
		Expect().
		Status(http.StatusBadRequest).
		HasContentType("text/html", "utf-8").
		Body()
	assertInvalidSharingUnavailableErrorPage(t, body)
}

func TestConcurrentAcceptsSendOneAnswer(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eOwner, _, _ := env.createClients(t)
	sharingID := createDirectRecipientDriveSharing(
		t,
		env.acme,
		eOwner,
		env.acmeToken,
		"Betty direct",
		"betty@example.net",
		env.tsB.URL,
		"Idempotent send answer",
		"Idempotent send answer",
	)

	waitForSharingOnRecipient(t, env.betty, sharingID)

	FakeOwnerInstanceForSharing(t, env.betty, env.tsA.URL, sharingID)

	firstAttempt, err := sharing.FindSharing(env.betty, sharingID)
	require.NoError(t, err)
	secondAttempt, err := sharing.FindSharing(env.betty, sharingID)
	require.NoError(t, err)

	state := firstAttempt.Credentials[0].State
	require.NotEmpty(t, state)

	start := make(chan struct{})
	errs := make(chan error, 2)
	for _, attempt := range []*sharing.Sharing{firstAttempt, secondAttempt} {
		attempt := attempt
		go func() {
			<-start
			errs <- attempt.Accept(env.betty, state)
		}()
	}
	close(start)

	err1 := <-errs
	err2 := <-errs
	require.NoError(t, err1)
	require.NoError(t, err2)

	recipientSharing, err := sharing.FindSharing(env.betty, sharingID)
	require.NoError(t, err)
	require.True(t, recipientSharing.Active)
	require.Len(t, recipientSharing.Members, 2)
	require.Equal(t, sharing.MemberStatusReady, recipientSharing.Members[1].Status)
	requireSameDriveCredentials(t, env.acme, recipientSharing)
}

func TestDriveAutoAcceptAfterDiscoveryAuthorizeDoesNotConflict(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupDriveAutoAcceptEnv(t, 200*time.Millisecond)

	sharingID, _, _ := createSharedDrive(
		t,
		DriveCreationMethodLegacy,
		env.ownerInstance,
		env.ownerAppToken,
		env.ownerURL,
		"Discovery auto-accept drive",
		"Discovery auto-accept test drive",
		[]RecipientInfo{{Name: "Recipient", Email: "recipient@example.com"}},
	)

	loginSharingRecipient(t, env.eRecipient)
	authorizeLink := prepareSharingAuthorizeLink(t, env.ownerInstance, "Recipient", sharingID, env.eOwner, env.recipientURL)

	recipientSharing := waitForSharingOnRecipient(t, env.recipientInstance, sharingID)
	FakeOwnerInstanceForSharing(t, env.recipientInstance, env.ownerURL, sharingID)
	require.False(t, recipientSharing.Active)

	assertNoAutoAcceptJobForSharing(t, env.recipientInstance, sharingID)
	openSharingAuthorize(t, env.eRecipient, authorizeLink, sharingID)
	waitForDriveSharingReadyOnOwner(t, env.eOwner, env.ownerAppToken, sharingID)
	waitForDriveSharingActiveOnRecipient(t, env.recipientInstance, sharingID)

	authorizeURL, err := url.Parse(authorizeLink)
	require.NoError(t, err)
	state := authorizeURL.Query().Get("state")
	discoveryPath := "/sharings/" + sharingID + "/discovery"
	location := env.eOwner.GET(discoveryPath).
		WithQuery("state", state).
		WithRedirectPolicy(httpexpect.DontFollowRedirects).
		Expect().Status(http.StatusFound).Header("Location").IsEqual(authorizeLink).Raw()
	openSharingAuthorize(t, env.eRecipient, location, sharingID)

	env.eOwner.POST(discoveryPath).
		WithFormField("state", state).
		WithFormField("slug", "other.example.com").
		WithRedirectPolicy(httpexpect.DontFollowRedirects).
		Expect().Status(http.StatusFound).Header("Location").IsEqual(authorizeLink)

	env.eOwner.POST(discoveryPath).
		WithHeader("Accept", "application/json").
		WithFormField("state", state).
		WithFormField("slug", env.recipientURL).
		Expect().Status(http.StatusOK).JSON().Object().
		HasValue("redirect", authorizeLink).
		HasValue("email", "recipient@example.com")
}

func TestFileRootSharedDriveAuthorizeRedirect(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDriveParticipants(t, nil)
	eA, eB, _ := env.createClients(t)
	rootFileID := createFile(t, eA, "", "SharedDriveRootFile.txt", env.acmeToken)
	sharingID, _ := createFileRootSharedDrive(
		t,
		env.acme,
		env.acmeToken,
		env.tsA.URL,
		rootFileID,
		"File-root authorize redirect",
		[]RecipientInfo{{Name: "Betty", Email: "betty@example.net"}},
	)

	loginSharingRecipient(t, eB)
	authorizeLink := prepareSharingAuthorizeLink(t, env.acme, "Betty", sharingID, eA, env.tsB.URL)
	FakeOwnerInstanceForSharing(t, env.betty, env.tsA.URL, sharingID)

	authorizeURL, err := url.Parse(authorizeLink)
	require.NoError(t, err)
	state := authorizeURL.Query().Get("state")
	require.NotEmpty(t, state)

	eB.GET(authorizeURL.Path).
		WithQuery("sharing_id", sharingID).
		WithQuery("state", state).
		WithRedirectPolicy(httpexpect.DontFollowRedirects).
		Expect().
		Status(http.StatusSeeOther).
		Header("Location").
		Contains("#/sharings/shareddrive/" + sharingID + "/file/" + rootFileID)
}

func TestSharedDriveAcceptance(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)

	t.Run("RecipientSeesReadyStatus", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		obj := eB.GET("/sharings/"+env.firstSharingID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		attrs := obj.Value("data").Object().Value("attributes").Object()
		members := attrs.Value("members").Array()
		members.Length().Ge(2)
		members.Value(1).Object().Value("status").IsEqual("ready")
	})

	t.Run("OwnerSeesRecipientReadyStatus", func(t *testing.T) {
		eA, _, _ := env.createClients(t)

		obj := eA.GET("/sharings/"+env.firstSharingID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		attrs := obj.Value("data").Object().Value("attributes").Object()
		members := attrs.Value("members").Array()
		members.Length().Ge(2)
		members.Value(1).Object().Value("status").IsEqual("ready")
	})

	t.Run("AcceptNewDriveViaPOST", func(t *testing.T) {
		// Create a new drive that Dave hasn't accepted yet
		newSharingID, _, _ := createSharedDrive(
			t,
			DriveCreationMethodLegacy,
			env.acme,
			env.acmeToken,
			env.tsA.URL,
			"Drive for Dave POST acceptance",
			"Testing POST acceptance flow",
			nil,
		)

		// Dave accepts the sharing
		acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, newSharingID)

		// Verify Dave can now access the sharing
		_, _, eD := env.createClients(t)
		eD.GET("/sharings/"+newSharingID).
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(200)
	})

	t.Run("AcceptNewDriveViaAPI", func(t *testing.T) {
		newSharingID, _, _ := createSharedDrive(
			t,
			DriveCreationMethodLegacy,
			env.acme,
			env.acmeToken,
			env.tsA.URL,
			"Drive for Dave API acceptance",
			"Testing API acceptance flow",
			nil,
		)
		eA, _, _ := env.createClients(t)
		prepareSharingAuthorizeLink(t, env.acme, "Dave", newSharingID, eA, env.tsD.URL)
		FakeOwnerInstanceForSharing(t, env.dave, env.tsA.URL, newSharingID)

		statuses := make(chan int, 2)
		var wg sync.WaitGroup
		for range 2 {
			wg.Go(func() {
				req, _ := http.NewRequest(http.MethodPost, env.tsD.URL+"/sharings/drives/"+newSharingID+"/accept", nil)
				req.Header.Set("Authorization", "Bearer "+env.daveToken)
				res, err := http.DefaultClient.Do(req)
				if err != nil {
					statuses <- 0
					return
				}
				res.Body.Close()
				statuses <- res.StatusCode
			})
		}
		wg.Wait()
		close(statuses)
		for status := range statuses {
			require.Equal(t, http.StatusOK, status)
		}

		s, err := sharing.FindSharing(env.dave, newSharingID)
		require.NoError(t, err)
		require.True(t, s.Active)
		shortcut, err := env.dave.VFS().FileByID(s.ShortcutID)
		require.NoError(t, err)
		require.Equal(t, "seen", shortcut.Metadata["sharing"].(map[string]interface{})["status"])

		requireSameDriveCredentials(t, env.acme, s)
	})

	t.Run("AcceptDriveViaAPIAgainAfterUnsavedAcceptance", func(t *testing.T) {
		newSharingID, _, _ := createSharedDrive(
			t,
			DriveCreationMethodLegacy,
			env.acme,
			env.acmeToken,
			env.tsA.URL,
			"Drive for Dave API retry",
			"Testing API acceptance retry",
			nil,
		)
		eA, _, eD := env.createClients(t)
		prepareSharingAuthorizeLink(t, env.acme, "Dave", newSharingID, eA, env.tsD.URL)
		FakeOwnerInstanceForSharing(t, env.dave, env.tsA.URL, newSharingID)
		notAccepted, err := sharing.FindSharing(env.dave, newSharingID)
		require.NoError(t, err)

		eD.POST("/sharings/drives/"+newSharingID+"/accept").
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(200)

		// The owner has the answer, but the recipient lost it
		accepted, err := sharing.FindSharing(env.dave, newSharingID)
		require.NoError(t, err)
		notAccepted.SetRev(accepted.Rev())
		require.NoError(t, couchdb.UpdateDoc(env.dave, notAccepted))

		eD.POST("/sharings/drives/"+newSharingID+"/accept").
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(200)

		s, err := sharing.FindSharing(env.dave, newSharingID)
		require.NoError(t, err)
		require.True(t, s.Active)
		requireSameDriveCredentials(t, env.acme, s)
	})

	t.Run("AcceptDriveViaAPIWithUnreachableOwnerFails", func(t *testing.T) {
		newSharingID, _, _ := createSharedDrive(
			t,
			DriveCreationMethodLegacy,
			env.acme,
			env.acmeToken,
			env.tsA.URL,
			"Drive for Dave unreachable owner",
			"Testing API acceptance failure",
			nil,
		)
		eA, _, eD := env.createClients(t)
		prepareSharingAuthorizeLink(t, env.acme, "Dave", newSharingID, eA, env.tsD.URL)
		FakeOwnerInstanceForSharing(t, env.dave, "http://127.0.0.1:1", newSharingID)
		invitation, err := sharing.FindSharing(env.dave, newSharingID)
		require.NoError(t, err)
		require.NoError(t, invitation.CreateDriveShortcut(env.dave, false))

		eD.POST("/sharings/drives/"+newSharingID+"/accept").
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(http.StatusBadGateway)

		s, err := sharing.FindSharing(env.dave, newSharingID)
		require.NoError(t, err)
		require.False(t, s.Active)
		shortcut, err := env.dave.VFS().FileByID(s.ShortcutID)
		require.NoError(t, err)
		require.Equal(t, "new", shortcut.Metadata["sharing"].(map[string]interface{})["status"])
	})

	t.Run("AcceptDriveViaAPIAsOwnerFails", func(t *testing.T) {
		eA, _, _ := env.createClients(t)
		eA.POST("/sharings/drives/"+env.firstSharingID+"/accept").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(400)
	})
}

func TestSharedDriveDelegatedRecipientAddition(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	_, eBetty, eDave := env.createClients(t)

	t.Run("WriteRecipientCanInviteReadWrite", func(t *testing.T) {
		sharingID := createAcceptedSharedDriveForRecipient(
			t,
			env,
			RecipientInfo{Name: "Betty", Email: "betty@example.net", ReadOnly: false},
			env.betty,
			env.tsB.URL,
		)
		contact := createContact(t, env.betty, "Charlie", "charlie@example.net")

		eBetty.POST("/sharings/"+sharingID+"/recipients").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithHeader("Content-Type", jsonAPIContentType).
			WithBytes(makeAddRecipientsPayload(t, sharingID, "recipients", contact.ID())).
			Expect().Status(http.StatusOK)

		added := findSharingMemberByEmail(t, env.acme, sharingID, "charlie@example.net")
		require.False(t, added.ReadOnly)
	})

	t.Run("WriteRecipientCanInviteReadOnly", func(t *testing.T) {
		sharingID := createAcceptedSharedDriveForRecipient(
			t,
			env,
			RecipientInfo{Name: "Betty", Email: "betty@example.net", ReadOnly: false},
			env.betty,
			env.tsB.URL,
		)
		contact := createContact(t, env.betty, "Rita", "rita@example.net")

		eBetty.POST("/sharings/"+sharingID+"/recipients").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithHeader("Content-Type", jsonAPIContentType).
			WithBytes(makeAddRecipientsPayload(t, sharingID, "read_only_recipients", contact.ID())).
			Expect().Status(http.StatusOK)

		added := findSharingMemberByEmail(t, env.acme, sharingID, "rita@example.net")
		require.True(t, added.ReadOnly)
	})

	t.Run("AlreadyActiveRecipientIsIgnoredInMixedBatch", func(t *testing.T) {
		sharingID := createAcceptedSharedDriveForRecipient(
			t,
			env,
			RecipientInfo{Name: "Betty", Email: "betty@example.net", ReadOnly: false},
			env.betty,
			env.tsB.URL,
		)
		charlie := createContact(t, env.betty, "Charlie Mixed", "charlie-mixed@example.net")
		duplicate := createContact(t, env.betty, "Betty Duplicate", "betty@example.net")
		erin := createContact(t, env.betty, "Erin Mixed", "erin-mixed@example.net")

		eBetty.POST("/sharings/"+sharingID+"/recipients").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithHeader("Content-Type", jsonAPIContentType).
			WithBytes(makeAddRecipientsPayload(t, sharingID, "recipients", charlie.ID(), duplicate.ID(), erin.ID())).
			Expect().Status(http.StatusOK)

		s, err := sharing.FindSharing(env.acme, sharingID)
		require.NoError(t, err)
		require.Len(t, s.Members, 4)
		require.Equal(t, sharing.MemberStatusReady, findSharingMemberByEmail(t, env.acme, sharingID, "betty@example.net").Status)
		findSharingMemberByEmail(t, env.acme, sharingID, "charlie-mixed@example.net")
		findSharingMemberByEmail(t, env.acme, sharingID, "erin-mixed@example.net")

		bettyCount := 0
		for _, member := range s.Members {
			if member.Email == "betty@example.net" {
				bettyCount++
			}
		}
		require.Equal(t, 1, bettyCount)
		require.ElementsMatch(t, []string{"Charlie Mixed", "Erin Mixed"}, sharingInvitationRecipientNames(t, env.betty, sharingID))
	})

	t.Run("CredentialsArePersistedBeforeCozyAutoAccept", func(t *testing.T) {
		cfg := config.GetConfig()
		prevContexts := cfg.Contexts
		cfg.Contexts = map[string]interface{}{
			config.DefaultInstanceContext: map[string]interface{}{
				"sharing": map[string]interface{}{
					"auto_accept_trusted": true,
					"trusted_domains":     []interface{}{"127.0.0.1"},
				},
			},
		}
		t.Cleanup(func() { cfg.Contexts = prevContexts })
		sharingID := createAcceptedSharedDriveForRecipient(
			t,
			env,
			RecipientInfo{Name: "Betty Auto Accept", Email: "betty@example.net", ReadOnly: false},
			env.betty,
			env.tsB.URL,
		)
		eOwner, eBetty, _ := env.createClients(t)

		ownerSharing, err := sharing.FindSharing(env.acme, sharingID)
		require.NoError(t, err)
		require.NotEmpty(t, ownerSharing.Rules)
		require.NotEmpty(t, ownerSharing.Rules[0].Values)
		fileID := createFile(t, eOwner, ownerSharing.Rules[0].Values[0], "auto-accept.txt", env.acmeToken)

		render, _ := statik.NewDirRenderer("../../assets")
		autoAcceptResult := make(chan error, 1)
		var invitee *instance.Instance
		invitee, inviteeToken, inviteeServer := newDriveRecipientTestServer(
			t,
			testify(t, "delegated_auto_accept_invitee"),
			"invitee-auto-accept@example.net",
			"Invitee Auto Accept",
			render,
			map[string]func(*echo.Group){
				"/sharings": func(g *echo.Group) {
					g.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
						return func(c echo.Context) error {
							if err := next(c); err != nil {
								return err
							}
							if c.Request().Method != http.MethodPut ||
								c.QueryParam("shortcut") != "true" ||
								c.Param("sharing-id") != sharingID {
								return nil
							}

							recipientSharing, err := sharing.FindSharing(invitee, sharingID)
							if err == nil && (len(recipientSharing.Members) == 0 || len(recipientSharing.Credentials) == 0) {
								err = sharing.ErrInvalidSharing
							}
							if err == nil {
								recipientSharing.Members[0].Instance = env.tsA.URL
								err = couchdb.UpdateDoc(invitee, recipientSharing)
							}
							if err == nil {
								err = sharing.HandleAutoAccept(invitee, &sharing.AutoAcceptMsg{
									SharingID: sharingID,
									State:     recipientSharing.Credentials[0].State,
								})
							}
							select {
							case autoAcceptResult <- err:
							default:
							}
							return nil
						}
					})
					sharings.Routes(g)
				},
			},
		)

		inviteeContact := createContactWithCozy(
			t,
			env.betty,
			"Invitee Auto Accept",
			"invitee-auto-accept@example.net",
			inviteeServer.URL,
		)
		duplicate := createContactWithCozy(
			t,
			env.betty,
			"Betty Duplicate",
			"betty@example.net",
			env.tsB.URL,
		)

		eBetty.POST("/sharings/"+sharingID+"/recipients").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithHeader("Content-Type", jsonAPIContentType).
			WithBytes(makeAddRecipientsPayload(t, sharingID, "recipients", inviteeContact.ID(), duplicate.ID())).
			Expect().Status(http.StatusOK)

		select {
		case err := <-autoAcceptResult:
			require.NoError(t, err)
		case <-time.After(5 * time.Second):
			require.FailNow(t, "auto-accept did not run during the shortcut request")
		}

		require.Eventually(t, func() bool {
			s, err := sharing.FindSharing(env.acme, sharingID)
			if err != nil {
				return false
			}
			for _, member := range s.Members {
				if member.Email == "invitee-auto-accept@example.net" {
					return member.Status == sharing.MemberStatusReady
				}
			}
			return false
		}, 5*time.Second, 50*time.Millisecond, "owner should see the auto-accepted recipient as ready")

		require.Eventually(t, func() bool {
			s, err := sharing.FindSharing(invitee, sharingID)
			return err == nil && s.Active
		}, 5*time.Second, 50*time.Millisecond, "invitee sharing should be active")

		require.Eventually(t, func() bool {
			req, err := http.NewRequestWithContext(
				context.Background(),
				http.MethodGet,
				inviteeServer.URL+"/sharings/drives/"+sharingID+"/"+fileID,
				nil,
			)
			if err != nil {
				return false
			}
			req.Header.Set("Authorization", "Bearer "+inviteeToken)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				return false
			}
			_ = res.Body.Close()
			return res.StatusCode == http.StatusOK
		}, 10*time.Second, 100*time.Millisecond, "auto-accepted recipient should access shared files")
	})

	t.Run("GroupMemberWithoutAddressIsSynchronizedWithoutInvitation", func(t *testing.T) {
		sharingID := createAcceptedSharedDriveForRecipient(
			t,
			env,
			RecipientInfo{Name: "Betty", Email: "betty@example.net", ReadOnly: false},
			env.betty,
			env.tsB.URL,
		)
		group := createGroupOnInstance(t, env.betty, "No address group")
		groupMember := contact.New()
		groupMember.M["fullname"] = "No Address"
		groupMember.M["relationships"] = map[string]interface{}{
			"groups": map[string]interface{}{
				"data": []interface{}{
					map[string]interface{}{
						"_id":   group.ID(),
						"_type": consts.Groups,
					},
				},
			},
		}
		require.NoError(t, couchdb.CreateDoc(env.betty, groupMember))

		eBetty.POST("/sharings/"+sharingID+"/recipients").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithHeader("Content-Type", jsonAPIContentType).
			WithBytes(mustJSON(t, map[string]interface{}{
				"data": map[string]interface{}{
					"type": consts.Sharings,
					"id":   sharingID,
					"relationships": map[string]interface{}{
						"recipients": map[string]interface{}{
							"data": []map[string]interface{}{
								{"id": group.ID(), "type": consts.Groups},
							},
						},
					},
				},
			})).
			Expect().Status(http.StatusOK)

		for _, inst := range []*instance.Instance{env.acme, env.betty} {
			member := findSharingMemberByName(t, inst, sharingID, "No Address")
			require.Equal(t, sharing.MemberStatusMailNotSent, member.Status)
			require.True(t, member.OnlyInGroups)
			require.Empty(t, member.Email)
			require.Empty(t, member.Instance)
		}
		require.Empty(t, sharingInvitationRecipientNames(t, env.betty, sharingID))
	})

	t.Run("GroupColorIsPropagated", func(t *testing.T) {
		sharingID := createAcceptedSharedDriveForRecipient(
			t,
			env,
			RecipientInfo{Name: "Betty", Email: "betty@example.net", ReadOnly: false},
			env.betty,
			env.tsB.URL,
		)
		group := createGroupOnInstance(t, env.betty, "Marketing")
		group.M["color"] = "#3367D6"
		require.NoError(t, couchdb.UpdateDoc(env.betty, group))
		createContactInGroupWithCozy(
			t,
			env.betty,
			group,
			"Charlie Group",
			"charlie-group@example.net",
			"",
		)

		eBetty.POST("/sharings/"+sharingID+"/recipients").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithHeader("Content-Type", jsonAPIContentType).
			WithBytes(mustJSON(t, map[string]interface{}{
				"data": map[string]interface{}{
					"type": consts.Sharings,
					"id":   sharingID,
					"relationships": map[string]interface{}{
						"recipients": map[string]interface{}{
							"data": []map[string]interface{}{
								{"id": group.ID(), "type": consts.Groups},
							},
						},
					},
				},
			})).
			Expect().Status(http.StatusOK)

		ownerSharing, err := sharing.FindSharing(env.acme, sharingID)
		require.NoError(t, err)
		require.NotEmpty(t, ownerSharing.Groups)
		require.Equal(t, "#3367D6", ownerSharing.Groups[len(ownerSharing.Groups)-1].Color)
	})

	t.Run("ReadOnlyRecipientCanInviteReadOnly", func(t *testing.T) {
		sharingID := createAcceptedSharedDriveForRecipient(
			t,
			env,
			RecipientInfo{Name: "Dave", Email: "dave@example.net", ReadOnly: true},
			env.dave,
			env.tsD.URL,
		)
		contact := createContact(t, env.dave, "Erin", "erin@example.net")

		eDave.POST("/sharings/"+sharingID+"/recipients").
			WithHeader("Authorization", "Bearer "+env.daveToken).
			WithHeader("Content-Type", jsonAPIContentType).
			WithBytes(makeAddRecipientsPayload(t, sharingID, "read_only_recipients", contact.ID())).
			Expect().Status(http.StatusOK)

		added := findSharingMemberByEmail(t, env.acme, sharingID, "erin@example.net")
		require.True(t, added.ReadOnly)
	})

	t.Run("ReadOnlyRecipientCannotInviteReadWrite", func(t *testing.T) {
		sharingID := createAcceptedSharedDriveForRecipient(
			t,
			env,
			RecipientInfo{Name: "Dave", Email: "dave@example.net", ReadOnly: true},
			env.dave,
			env.tsD.URL,
		)
		contact := createContact(t, env.dave, "Mallory", "mallory@example.net")

		eDave.POST("/sharings/"+sharingID+"/recipients").
			WithHeader("Authorization", "Bearer "+env.daveToken).
			WithHeader("Content-Type", jsonAPIContentType).
			WithBytes(makeAddRecipientsPayload(t, sharingID, "recipients", contact.ID())).
			Expect().Status(http.StatusForbidden)

		s, err := sharing.FindSharing(env.acme, sharingID)
		require.NoError(t, err)
		require.Len(t, s.Members, 2)
	})
}

func TestSharedDriveDelegatedRecipientRemoval(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, eBetty, eDave := env.createClients(t)

	t.Run("WriteRecipientCanRemoveAnotherRecipient", func(t *testing.T) {
		sharingID, rootDirID, _ := createSharedDrive(
			t,
			DriveCreationMethodLegacy,
			env.acme,
			env.acmeToken,
			env.tsA.URL,
			"Delegated Recipient Removal Drive",
			"Drive for delegated recipient removal tests",
			nil,
		)
		acceptSharedDriveForBetty(t, env.acme, env.betty, env.tsA.URL, env.tsB.URL, sharingID)
		acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, sharingID)
		FakeOwnerInstanceForSharing(t, env.betty, env.acme.PageURL("", nil), sharingID)
		fileID := createFile(t, eA, rootDirID, "DelegatedRemoval.txt", env.acmeToken)

		eDave.GET("/sharings/drives/"+sharingID+"/"+fileID).
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(http.StatusOK)

		eBetty.DELETE("/sharings/"+sharingID+"/recipients/2").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(http.StatusNoContent)

		removed := findSharingMemberByEmail(t, env.acme, sharingID, "dave@example.net")
		require.Equal(t, sharing.MemberStatusRevoked, removed.Status)

		eDave.GET("/sharings/drives/"+sharingID+"/"+fileID).
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(http.StatusForbidden)
	})

	t.Run("ExpiredAccessTokenIsRefreshedForLocalOwner", func(t *testing.T) {
		sharingID, _, _ := createSharedDrive(
			t,
			DriveCreationMethodLegacy,
			env.acme,
			env.acmeToken,
			env.tsA.URL,
			"Delegated Recipient Removal Expired Token Drive",
			"Drive for expired delegated recipient token tests",
			nil,
		)
		acceptSharedDriveForBetty(t, env.acme, env.betty, env.tsA.URL, env.tsB.URL, sharingID)
		acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, sharingID)

		previousLocalInstanceFromURL := sharings.LocalInstanceFromURL
		sharings.LocalInstanceFromURL = func(rawURL string) *instance.Instance {
			if rawURL == env.tsA.URL {
				return env.acme
			}
			return previousLocalInstanceFromURL(rawURL)
		}
		t.Cleanup(func() {
			sharings.LocalInstanceFromURL = previousLocalInstanceFromURL
		})

		recipientSharing, err := sharing.FindSharing(env.betty, sharingID)
		require.NoError(t, err)
		require.NotEmpty(t, recipientSharing.Credentials)
		credentials := &recipientSharing.Credentials[0]
		require.NotNil(t, credentials.Client)
		require.NotNil(t, credentials.AccessToken)
		require.NotEmpty(t, credentials.AccessToken.RefreshToken)

		expiredToken, err := env.acme.MakeJWT(
			consts.AccessTokenAudience,
			credentials.Client.ClientID,
			credentials.AccessToken.Scope,
			"",
			time.Now().Add(-consts.AccessTokenValidityDuration-time.Minute),
		)
		require.NoError(t, err)
		credentials.AccessToken.AccessToken = expiredToken
		require.NoError(t, couchdb.UpdateDoc(env.betty, recipientSharing))

		eBetty.DELETE("/sharings/"+sharingID+"/recipients/2").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(http.StatusNoContent).
			Header(echo.HeaderWWWAuthenticate).Empty()

		removed := findSharingMemberByEmail(t, env.acme, sharingID, "dave@example.net")
		require.Equal(t, sharing.MemberStatusRevoked, removed.Status)

		refreshedSharing, err := sharing.FindSharing(env.betty, sharingID)
		require.NoError(t, err)
		require.NotEmpty(t, refreshedSharing.Credentials)
		require.NotNil(t, refreshedSharing.Credentials[0].AccessToken)
		require.NotEqual(t, expiredToken, refreshedSharing.Credentials[0].AccessToken.AccessToken)
	})

	t.Run("ExpiredAccessTokenIsRefreshedForRemoteOwner", func(t *testing.T) {
		sharingID, _, _ := createSharedDrive(
			t,
			DriveCreationMethodLegacy,
			env.acme,
			env.acmeToken,
			env.tsA.URL,
			"Delegated Recipient Removal Expired Token Remote Drive",
			"Drive for expired delegated recipient token tests against a remote owner",
			nil,
		)
		acceptSharedDriveForBetty(t, env.acme, env.betty, env.tsA.URL, env.tsB.URL, sharingID)
		acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, sharingID)

		// Force the remote path: pretend the owner instance lives on another
		// stack, so the removal goes through DelegateRevokeRecipient over HTTP.
		previousLocalInstanceFromURL := sharings.LocalInstanceFromURL
		sharings.LocalInstanceFromURL = func(rawURL string) *instance.Instance {
			return nil
		}
		t.Cleanup(func() {
			sharings.LocalInstanceFromURL = previousLocalInstanceFromURL
		})

		recipientSharing, err := sharing.FindSharing(env.betty, sharingID)
		require.NoError(t, err)
		require.NotEmpty(t, recipientSharing.Credentials)
		credentials := &recipientSharing.Credentials[0]
		require.NotNil(t, credentials.Client)
		require.NotNil(t, credentials.AccessToken)
		require.NotEmpty(t, credentials.AccessToken.RefreshToken)

		expiredToken, err := env.acme.MakeJWT(
			consts.AccessTokenAudience,
			credentials.Client.ClientID,
			credentials.AccessToken.Scope,
			"",
			time.Now().Add(-consts.AccessTokenValidityDuration-time.Minute),
		)
		require.NoError(t, err)
		credentials.AccessToken.AccessToken = expiredToken
		require.NoError(t, couchdb.UpdateDoc(env.betty, recipientSharing))

		eBetty.DELETE("/sharings/"+sharingID+"/recipients/2").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(http.StatusNoContent).
			Header(echo.HeaderWWWAuthenticate).Empty()

		removed := findSharingMemberByEmail(t, env.acme, sharingID, "dave@example.net")
		require.Equal(t, sharing.MemberStatusRevoked, removed.Status)

		refreshedSharing, err := sharing.FindSharing(env.betty, sharingID)
		require.NoError(t, err)
		require.NotEmpty(t, refreshedSharing.Credentials)
		require.NotNil(t, refreshedSharing.Credentials[0].AccessToken)
		require.NotEqual(t, expiredToken, refreshedSharing.Credentials[0].AccessToken.AccessToken)
	})

	t.Run("ReadOnlyRecipientCannotRemoveAnotherRecipient", func(t *testing.T) {
		sharingID, _, _ := createSharedDrive(
			t,
			DriveCreationMethodLegacy,
			env.acme,
			env.acmeToken,
			env.tsA.URL,
			"Delegated Recipient Removal Read Only Drive",
			"Drive for read-only delegated recipient removal tests",
			nil,
		)
		acceptSharedDriveForBetty(t, env.acme, env.betty, env.tsA.URL, env.tsB.URL, sharingID)
		acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, sharingID)
		FakeOwnerInstanceForSharing(t, env.dave, env.acme.PageURL("", nil), sharingID)

		eDave.DELETE("/sharings/"+sharingID+"/recipients/1").
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(http.StatusForbidden)

		betty := findSharingMemberByEmail(t, env.acme, sharingID, "betty@example.net")
		require.Equal(t, sharing.MemberStatusReady, betty.Status)
	})
}

// TestSharedDriveDeletedRecipientAddedGroup tests that when a group added by a
// recipient of a shared drive is deleted on that recipient's instance, the
// group is revoked on the owner and the change is propagated.
func TestSharedDriveDeletedRecipientAddedGroup(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)

	addRecipientGroup := func(t *testing.T, e *httpexpect.Expect, token, sharingID string, contactInst *instance.Instance, group *contact.Group, contactName, contactEmail string) {
		t.Helper()
		createContactInGroupWithCozy(t, contactInst, group, contactName, contactEmail, "")
		e.POST("/sharings/"+sharingID+"/recipients").
			WithHeader("Authorization", "Bearer "+token).
			WithHeader("Content-Type", jsonAPIContentType).
			WithBytes(mustJSON(t, map[string]interface{}{
				"data": map[string]interface{}{
					"type": consts.Sharings,
					"id":   sharingID,
					"relationships": map[string]interface{}{
						"recipients": map[string]interface{}{
							"data": []map[string]interface{}{
								{"id": group.ID(), "type": consts.Groups},
							},
						},
					},
				},
			})).
			Expect().Status(http.StatusOK)
	}

	findGroupIndex := func(inst *instance.Instance, sharingID, groupID string) int {
		s, err := sharing.FindSharing(inst, sharingID)
		require.NoError(t, err)
		for i, g := range s.Groups {
			if g.ID == groupID {
				return i
			}
		}
		return -1
	}

	setupDrive := func(t *testing.T, description string) string {
		t.Helper()
		// Both Betty and Dave must be read-write: the tests add groups on
		// their behalf, which a read-only recipient cannot do.
		recipients := []RecipientInfo{
			{Name: "Betty", Email: "betty@example.net", ReadOnly: false},
			{Name: "Dave", Email: "dave@example.net", ReadOnly: false},
		}
		sharingID, _, _ := createSharedDrive(
			t,
			DriveCreationMethodLegacy,
			env.acme,
			env.acmeToken,
			env.tsA.URL,
			description,
			"Drive for deleted recipient group tests",
			recipients,
		)
		acceptSharedDriveForBetty(t, env.acme, env.betty, env.tsA.URL, env.tsB.URL, sharingID)
		acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, sharingID)
		return sharingID
	}

	t.Run("DeletedGroupAddedByRecipientIsRevokedOnOwner", func(t *testing.T) {
		_, eBetty, _ := env.createClients(t)
		sharingID := setupDrive(t, "Deleted Recipient Group Drive")

		// Betty adds her own group to the drive
		group := createGroupOnInstance(t, env.betty, "Betty Team")
		addRecipientGroup(t, eBetty, env.bettyToken, sharingID, env.betty, group, "Carol", "carol@example.net")

		groupIndex := findGroupIndex(env.acme, sharingID, group.ID())
		require.NotEqual(t, -1, groupIndex, "group should be on the owner sharing")
		ownerSharing, err := sharing.FindSharing(env.acme, sharingID)
		require.NoError(t, err)
		require.False(t, ownerSharing.Groups[groupIndex].Revoked)
		require.Equal(t, 1, ownerSharing.Groups[groupIndex].AddedBy, "group should be added by Betty")

		// Wait for the group to be replicated to Betty's copy of the sharing:
		// the deletion is processed against her local copy.
		require.Eventually(t, func() bool {
			recipientSharing, err := sharing.FindSharing(env.betty, sharingID)
			if err != nil {
				return false
			}
			for _, g := range recipientSharing.Groups {
				if g.ID == group.ID() && !g.Revoked {
					return true
				}
			}
			return false
		}, 10*time.Second, 100*time.Millisecond, "Betty's group should be replicated to her copy")

		// Betty deletes the group on her instance: the share-group worker
		// processes the deletion event on her instance.
		require.NoError(t, couchdb.DeleteDoc(env.betty, group))
		require.Eventually(t, func() bool {
			s, err := sharing.FindSharing(env.acme, sharingID)
			return err == nil && s.Groups[groupIndex].Revoked
		}, 10*time.Second, 50*time.Millisecond, "group should be revoked on the owner")

		// Owner: the group is revoked and Carol, only in that group, too.
		ownerSharing, err = sharing.FindSharing(env.acme, sharingID)
		require.NoError(t, err)
		assert.True(t, ownerSharing.Groups[groupIndex].Revoked)
		carol := findSharingMemberByEmail(t, env.acme, sharingID, "carol@example.net")
		require.Equal(t, sharing.MemberStatusRevoked, carol.Status)
		betty := findSharingMemberByEmail(t, env.acme, sharingID, "betty@example.net")
		require.NotEqual(t, sharing.MemberStatusRevoked, betty.Status)

		// The share-group worker marks the group revoked on Betty's copy of the
		// sharing once the owner has answered. Wait for it: a replay overlapping
		// the worker would write the same revision of the sharing and conflict.
		require.Eventually(t, func() bool {
			recipientSharing, err := sharing.FindSharing(env.betty, sharingID)
			if err != nil {
				return false
			}
			if groupIndex >= len(recipientSharing.Groups) {
				return false
			}
			return recipientSharing.Groups[groupIndex].Revoked
		}, 10*time.Second, 100*time.Millisecond, "revocation should be propagated to Betty")

		// Replaying the deletion event is a no-op.
		require.NoError(t, sharing.UpdateGroups(env.betty, job.ShareGroupMessage{
			DeletedGroupID: group.ID(),
		}))
		ownerSharing, err = sharing.FindSharing(env.acme, sharingID)
		require.NoError(t, err)
		assert.True(t, ownerSharing.Groups[groupIndex].Revoked)
		assert.Equal(t, sharing.MemberStatusRevoked, carol.Status)
	})

	t.Run("GroupAddedByAnotherRecipientCanBeRevoked", func(t *testing.T) {
		_, _, eDave := env.createClients(t)
		sharingID := setupDrive(t, "Foreign Recipient Group Drive")

		// Dave adds his own group to the drive
		group := createGroupOnInstance(t, env.dave, "Dave Team")
		addRecipientGroup(t, eDave, env.daveToken, sharingID, env.dave, group, "Erin", "erin@example.net")

		groupIndex := findGroupIndex(env.acme, sharingID, group.ID())
		require.NotEqual(t, -1, groupIndex)
		daveIndex := findSharingMemberIndexByEmail(t, env.acme, sharingID, "dave@example.net")
		ownerSharing, err := sharing.FindSharing(env.acme, sharingID)
		require.NoError(t, err)
		require.Equal(t, daveIndex, ownerSharing.Groups[groupIndex].AddedBy)

		// Betty's local copy must know the group before the deletion event.
		require.Eventually(t, func() bool {
			recipientSharing, err := sharing.FindSharing(env.betty, sharingID)
			if err != nil {
				return false
			}
			for _, g := range recipientSharing.Groups {
				if g.ID == group.ID() && !g.Revoked {
					return true
				}
			}
			return false
		}, 10*time.Second, 100*time.Millisecond, "Dave's group should be propagated to Betty")

		// Betty can revoke the group added by Dave, like a direct member.
		require.NoError(t, sharing.UpdateGroups(env.betty, job.ShareGroupMessage{
			DeletedGroupID: group.ID(),
		}))

		ownerSharing, err = sharing.FindSharing(env.acme, sharingID)
		require.NoError(t, err)
		assert.True(t, ownerSharing.Groups[groupIndex].Revoked)
		erin := findSharingMemberByEmail(t, env.acme, sharingID, "erin@example.net")
		require.Equal(t, sharing.MemberStatusRevoked, erin.Status)
	})

	t.Run("DeletedBeforeCreationIsPropagated", func(t *testing.T) {
		_, eBetty, _ := env.createClients(t)
		sharingID := setupDrive(t, "Deleted Before Propagation Drive")

		// Betty adds her own group to the drive and deletes it right away,
		// before the replication has brought the group back to her copy of
		// the sharing.
		group := createGroupOnInstance(t, env.betty, "Betty Race Team")
		addRecipientGroup(t, eBetty, env.bettyToken, sharingID, env.betty, group, "Fay", "fay@example.net")
		require.NoError(t, couchdb.DeleteDoc(env.betty, group))

		// Owner: the group is revoked and Fay, only in that group, too.
		groupIndex := findGroupIndex(env.acme, sharingID, group.ID())
		require.NotEqual(t, -1, groupIndex)
		require.Eventually(t, func() bool {
			s, err := sharing.FindSharing(env.acme, sharingID)
			return err == nil && s.Groups[groupIndex].Revoked
		}, 10*time.Second, 50*time.Millisecond, "group should be revoked on the owner")
		ownerSharing, err := sharing.FindSharing(env.acme, sharingID)
		require.NoError(t, err)
		assert.True(t, ownerSharing.Groups[groupIndex].Revoked)
		fay := findSharingMemberByEmail(t, env.acme, sharingID, "fay@example.net")
		require.Equal(t, sharing.MemberStatusRevoked, fay.Status)
	})
}

func TestSharedDriveDelegatedPendingRecipientManagement(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	_, eBetty, _ := env.createClients(t)

	sharingID, _, _ := createSharedDrive(
		t,
		DriveCreationMethodLegacy,
		env.acme,
		env.acmeToken,
		env.tsA.URL,
		"Delegated Pending Recipient Management Drive",
		"Drive for delegated pending recipient management tests",
		[]RecipientInfo{
			{Name: "Betty", Email: "betty@example.net", ReadOnly: false},
			{Name: "Charlie", Email: "charlie@example.net", ReadOnly: false},
		},
	)
	acceptSharedDriveForBetty(t, env.acme, env.betty, env.tsA.URL, env.tsB.URL, sharingID)

	charlieIndex := findSharingMemberIndexByEmail(t, env.acme, sharingID, "charlie@example.net")
	requireOwnerMemberState(t, env.acme, sharingID, "charlie@example.net", sharing.MemberStatusPendingInvitation, false)

	eBetty.POST(fmt.Sprintf("/sharings/%s/recipients/%d/readonly", sharingID, charlieIndex)).
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		Expect().Status(http.StatusNoContent)
	requireOwnerMemberState(t, env.acme, sharingID, "charlie@example.net", sharing.MemberStatusPendingInvitation, true)

	eBetty.DELETE(fmt.Sprintf("/sharings/%s/recipients/%d/readonly", sharingID, charlieIndex)).
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		Expect().Status(http.StatusNoContent)
	requireOwnerMemberState(t, env.acme, sharingID, "charlie@example.net", sharing.MemberStatusPendingInvitation, false)

	eBetty.DELETE(fmt.Sprintf("/sharings/%s/recipients/%d", sharingID, charlieIndex)).
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		Expect().Status(http.StatusNoContent)
	requireOwnerMemberState(t, env.acme, sharingID, "charlie@example.net", sharing.MemberStatusRevoked, false)
}

func TestSharedDriveAccess(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)

	t.Run("HEAD", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		t.Run("NonExistentFile", func(t *testing.T) {
			eB.HEAD("/sharings/drives/"+env.firstSharingID+"/nonexistent").
				WithHeader("Authorization", "Bearer "+env.bettyToken).
				Expect().Status(404)
		})

		t.Run("Directory", func(t *testing.T) {
			eB.HEAD("/sharings/drives/"+env.firstSharingID+"/"+env.firstRootDirID).
				WithHeader("Authorization", "Bearer "+env.bettyToken).
				Expect().Status(200)
		})

		t.Run("Subdirectory", func(t *testing.T) {
			eB.HEAD("/sharings/drives/"+env.firstSharingID+"/"+env.meetingsDirID).
				WithHeader("Authorization", "Bearer "+env.bettyToken).
				Expect().Status(200)
		})

		t.Run("File", func(t *testing.T) {
			eB.HEAD("/sharings/drives/"+env.firstSharingID+"/"+env.checklistID).
				WithHeader("Authorization", "Bearer "+env.bettyToken).
				Expect().Status(200)
		})

		t.Run("WithoutAuth", func(t *testing.T) {
			eB.HEAD("/sharings/drives/" + env.firstSharingID + "/" + env.checklistID).
				Expect().Status(401)
		})

		t.Run("WrongSharingID", func(t *testing.T) {
			eB.HEAD("/sharings/drives/wrong-id/"+env.checklistID).
				WithHeader("Authorization", "Bearer "+env.bettyToken).
				Expect().Status(404)
		})
	})

	t.Run("GET", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		t.Run("NonExistentFile", func(t *testing.T) {
			eB.GET("/sharings/drives/"+env.firstSharingID+"/nonexistent").
				WithHeader("Authorization", "Bearer "+env.bettyToken).
				Expect().Status(404)
		})

		t.Run("Directory", func(t *testing.T) {
			obj := eB.GET("/sharings/drives/"+env.firstSharingID+"/"+env.meetingsDirID).
				WithHeader("Authorization", "Bearer "+env.bettyToken).
				Expect().Status(200).
				JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
				Object()

			data := obj.Value("data").Object()
			data.Value("type").String().IsEqual("io.cozy.files")
			data.Value("id").String().IsEqual(env.meetingsDirID)
			attrs := data.Value("attributes").Object()
			attrs.Value("type").String().IsEqual("directory")
			attrs.Value("name").String().IsEqual("Meetings")
			attrs.Value("driveId").String().IsEqual(env.firstSharingID)
		})

		t.Run("File", func(t *testing.T) {
			obj := eB.GET("/sharings/drives/"+env.firstSharingID+"/"+env.checklistID).
				WithHeader("Authorization", "Bearer "+env.bettyToken).
				Expect().Status(200).
				JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
				Object()

			data := obj.Value("data").Object()
			data.Value("type").String().IsEqual("io.cozy.files")
			data.Value("id").String().IsEqual(env.checklistID)
			attrs := data.Value("attributes").Object()
			attrs.Value("type").String().IsEqual("file")
			attrs.Value("name").String().IsEqual("Checklist.txt")
			attrs.Value("mime").String().IsEqual("text/plain")
			attrs.Value("size").String().IsEqual("3")
		})

		t.Run("WithoutAuth", func(t *testing.T) {
			eB.GET("/sharings/drives/" + env.firstSharingID + "/" + env.meetingsDirID).
				Expect().Status(401)
		})

		t.Run("WrongSharingID", func(t *testing.T) {
			eB.GET("/sharings/drives/wrong-id/"+env.meetingsDirID).
				WithHeader("Authorization", "Bearer "+env.bettyToken).
				Expect().Status(404)
		})
	})
}

func TestSharedDriveChanges(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)

	t.Run("GetChangesFeed", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		obj := eB.GET("/sharings/drives/"+env.firstSharingID+"/_changes").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/json"}).
			Object()

		// Should have results array
		results := obj.Value("results").Array()
		results.NotEmpty()

		// Should have last_seq
		obj.Value("last_seq").String().NotEmpty()
	})

	t.Run("ChangesIncludeSharedFiles", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		obj := eB.GET("/sharings/drives/"+env.firstSharingID+"/_changes").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/json"}).
			Object()

		results := obj.Value("results").Array()

		// Find the checklist file in the results
		found := false
		for i := 0; i < int(results.Length().Raw()); i++ {
			change := results.Value(i).Object()
			if change.Value("id").String().Raw() == env.checklistID {
				found = true
				// Verify driveId is set
				change.Path("$.doc.driveId").String().IsEqual(env.firstSharingID)
				break
			}
		}
		require.True(t, found, "Checklist file should be in changes feed")
	})

	t.Run("ChangesExcludeUnsharedFiles", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		obj := eB.GET("/sharings/drives/"+env.firstSharingID+"/_changes").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/json"}).
			Object()

		results := obj.Value("results").Array()

		// The outsideOfShareID should either not be present or be marked as deleted
		for i := 0; i < int(results.Length().Raw()); i++ {
			change := results.Value(i).Object()
			if change.Value("id").String().Raw() == env.outsideOfShareID {
				// If present, should be marked as deleted
				change.Value("deleted").Boolean().IsTrue()
			}
		}
	})

	t.Run("ChangesWithoutAuth", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		eB.GET("/sharings/drives/" + env.firstSharingID + "/_changes").
			Expect().Status(401)
	})

	t.Run("ChangesWrongSharingID", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		eB.GET("/sharings/drives/wrong-id/_changes").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(404)
	})
}

func TestFileRootSharedDriveChanges(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDriveParticipants(t, nil)
	eA, eB, _ := env.createClients(t)

	rootFileID := createFile(t, eA, "", "FileRootChanges.txt", env.acmeToken)
	unrelatedFileID := createFile(t, eA, "", "OutsideInitialChanges.txt", env.acmeToken)
	sharingID, _ := createFileRootSharedDrive(
		t,
		env.acme,
		env.acmeToken,
		env.tsA.URL,
		rootFileID,
		"File-root changes drive",
		[]RecipientInfo{{Name: "Betty", Email: "betty@example.net", ReadOnly: false}},
	)
	acceptSharedDriveForBetty(t, env.acme, env.betty, env.tsA.URL, env.tsB.URL, sharingID)

	initial := eB.GET("/sharings/drives/"+sharingID+"/_changes").
		WithQuery("include_docs", true).
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		Expect().Status(200).
		JSON(httpexpect.ContentOpts{MediaType: "application/json"}).
		Object()

	lastSeq := initial.Value("last_seq").String().NotEmpty().Raw()
	results := initial.Value("results").Array()
	foundRoot := false
	foundUnrelated := false
	for i := 0; i < int(results.Length().Raw()); i++ {
		change := results.Value(i).Object()
		switch change.Value("id").String().Raw() {
		case rootFileID:
			foundRoot = true
			change.Path("$.doc.driveId").String().IsEqual(sharingID)
		case unrelatedFileID:
			foundUnrelated = true
		}
	}
	require.True(t, foundRoot, "root file should be present in file-root changes feed")
	require.False(t, foundUnrelated, "unrelated files should not be present in file-root changes feed")

	eA.PATCH("/sharings/drives/"+sharingID+"/"+rootFileID).
		WithHeader("Authorization", "Bearer "+env.acmeToken).
		WithHeader("Content-Type", "application/json").
		WithBytes([]byte(`{
			"data": {
				"type": "io.cozy.files",
				"id": "` + rootFileID + `",
				"attributes": {
					"name": "FileRootChangesRenamed.txt"
				}
			}
		}`)).
		Expect().Status(200)

	newUnrelatedFileID := createFile(t, eA, "", "OutsideSinceChanges.txt", env.acmeToken)

	since := eB.GET("/sharings/drives/"+sharingID+"/_changes").
		WithQuery("since", lastSeq).
		WithQuery("include_docs", true).
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		Expect().Status(200).
		JSON(httpexpect.ContentOpts{MediaType: "application/json"}).
		Object()

	sinceResults := since.Value("results").Array()
	foundRootUpdate := false
	foundNewUnrelated := false
	for i := 0; i < int(sinceResults.Length().Raw()); i++ {
		change := sinceResults.Value(i).Object()
		switch change.Value("id").String().Raw() {
		case rootFileID:
			foundRootUpdate = true
			change.Path("$.doc.driveId").String().IsEqual(sharingID)
			change.Path("$.doc.name").String().IsEqual("FileRootChangesRenamed.txt")
		case newUnrelatedFileID:
			foundNewUnrelated = true
		}
	}
	require.True(t, foundRootUpdate, "root file update should be present in file-root changes feed")
	require.False(t, foundNewUnrelated, "unrelated changes should be filtered out from file-root changes feed")
}

func TestSharedDriveCreation(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)

	t.Run("ListSharedDrives", func(t *testing.T) {
		eA, _, _ := env.createClients(t)

		obj := eA.GET("/sharings/drives").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		data := obj.Value("data").Array()
		data.Length().Ge(1) // At least one drive from setup

		// Verify first drive has expected structure
		sharingObj := data.Value(0).Object()
		sharingObj.Value("type").IsEqual("io.cozy.sharings")
		sharingObj.Value("id").String().NotEmpty()

		attrs := sharingObj.Value("attributes").Object()
		attrs.Value("app_slug").IsEqual("drive")
		attrs.Value("owner").IsEqual(true)
		attrs.Value("drive").IsEqual(true)
		attrs.Value("drive_root_type").IsEqual("directory")

		members := attrs.Value("members").Array()
		members.Length().Ge(2) // At least owner + Betty

		owner := members.Value(0).Object()
		owner.Value("status").IsEqual("owner")
	})

	t.Run("CreateAdditionalDrive", func(t *testing.T) {
		// Create a new shared drive
		sharingID, dirID, _ := createSharedDrive(
			t,
			DriveCreationMethodLegacy,
			env.acme,
			env.acmeToken,
			env.tsA.URL,
			"Additional Test Drive",
			"Drive created in TestSharedDriveCreation",
			nil,
		)

		require.NotEmpty(t, sharingID, "Sharing ID should not be empty")
		require.NotEmpty(t, dirID, "Directory ID should not be empty")

		// Verify the drive appears in the list
		eA, _, _ := env.createClients(t)
		obj := eA.GET("/sharings/drives").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		data := obj.Value("data").Array()
		data.Length().Ge(2) // Original + new drive
	})

	t.Run("CreateDriveFromFolder", func(t *testing.T) {
		sharingID, dirID, _ := createSharedDrive(
			t,
			DriveCreationMethodFromFolder,
			env.acme,
			env.acmeToken,
			env.tsA.URL,
			"Drive From Folder Test",
			"Drive created from existing folder",
			nil,
		)

		require.NotEmpty(t, sharingID, "Sharing ID should not be empty")
		require.NotEmpty(t, dirID, "Directory ID should not be empty")
	})

	t.Run("CreateDriveFromFile", func(t *testing.T) {
		eA, _, _ := env.createClients(t)
		fileID := createFile(t, eA, "", "SharedDriveFile.txt", env.acmeToken)

		obj := eA.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"description": "Drive created from file",
						"file_id": "%s"
					}
				}
			}`, consts.Sharings, fileID))).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		sharingID := obj.Path("$.data.id").String().NotEmpty().Raw()
		attrs := obj.Path("$.data.attributes").Object()
		attrs.Value("drive").Boolean().IsTrue()
		attrs.Value("drive_root_type").String().IsEqual("file")
		attrs.Value("description").String().IsEqual("Drive created from file")
		rule := attrs.Value("rules").Array().Value(0).Object()
		rule.Value("title").String().IsEqual("SharedDriveFile.txt")
		rule.Value("mime").String().IsEqual("text/plain")
		rule.Value("values").Array().Value(0).String().IsEqual(fileID)

		sharedFile, err := env.acme.VFS().FileByID(fileID)
		require.NoError(t, err)
		require.Contains(t, sharedFile.ReferencedBy, couchdb.DocReference{
			ID:   sharingID,
			Type: consts.Sharings,
		})

		eA.GET("/sharings/"+sharingID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().
			Path("$.data.attributes.drive_root_type").String().IsEqual("file")

		listObj := eA.GET("/sharings/drives").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		found := false
		for _, item := range listObj.Path("$.data").Array().Iter() {
			drive := item.Object()
			if drive.Value("id").String().Raw() != sharingID {
				continue
			}
			drive.Path("$.attributes.drive_root_type").String().IsEqual("file")
			found = true
		}
		require.True(t, found, "file-root shared drive should be listed")
	})

	t.Run("CreateDriveFromFolderViaFileID", func(t *testing.T) {
		eA, _, _ := env.createClients(t)
		dirID := createRootDirectory(t, eA, "SharedDriveFolderViaFileID", env.acmeToken)

		obj := eA.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"file_id": "%s"
					}
				}
			}`, consts.Sharings, dirID))).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		obj.Path("$.data.attributes.drive_root_type").String().IsEqual("directory")
		obj.Path("$.data.attributes.rules[0].values[0]").String().IsEqual(dirID)
	})

	t.Run("CreateDriveFromFileViaFolderID", func(t *testing.T) {
		eA, _, _ := env.createClients(t)
		fileID := createFile(t, eA, "", "SharedDriveFileViaFolderID.txt", env.acmeToken)

		obj := eA.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"folder_id": "%s"
					}
				}
			}`, consts.Sharings, fileID))).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		obj.Path("$.data.attributes.drive_root_type").String().IsEqual("file")
		obj.Path("$.data.attributes.rules[0].values[0]").String().IsEqual(fileID)
	})

	t.Run("LegacyDriveCreationInfersFileRootType", func(t *testing.T) {
		eA, _, _ := env.createClients(t)
		fileID := createFile(t, eA, "", "LegacyDriveFile.txt", env.acmeToken)

		obj := eA.POST("/sharings/").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"description": "Legacy file-root shared drive",
						"drive": true,
						"rules": [{
							"title": "LegacyDriveFile.txt",
							"doctype": "%s",
							"values": ["%s"]
						}]
					}
				}
			}`, consts.Sharings, consts.Files, fileID))).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		obj.Path("$.data.attributes.drive_root_type").String().IsEqual("file")
		obj.Path("$.data.attributes.rules[0].mime").String().IsEqual("text/plain")
	})

	t.Run("LegacyDriveCreationKeepsExplicitFileRootTypeAndAddsMime", func(t *testing.T) {
		eA, _, _ := env.createClients(t)
		fileID := createFile(t, eA, "", "LegacyExplicitDriveFile.txt", env.acmeToken)

		obj := eA.POST("/sharings/").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"description": "Legacy explicit file-root shared drive",
						"drive": true,
						"drive_root_type": "file",
						"rules": [{
							"title": "LegacyExplicitDriveFile.txt",
							"doctype": "%s",
							"values": ["%s"]
						}]
					}
				}
			}`, consts.Sharings, consts.Files, fileID))).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		obj.Path("$.data.attributes.drive_root_type").String().IsEqual("file")
		obj.Path("$.data.attributes.rules[0].mime").String().IsEqual("text/plain")
	})

	t.Run("LegacyDriveCreationOverridesClientFileRootMime", func(t *testing.T) {
		eA, _, _ := env.createClients(t)
		fileID := createFileWithMime(t, eA, "", "LegacyBinaryDriveFile.bin", env.acmeToken, "application/octet-stream")

		obj := eA.POST("/sharings/").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"description": "Legacy binary file-root shared drive",
						"drive": true,
						"drive_root_type": "file",
						"rules": [{
							"title": "LegacyBinaryDriveFile.bin",
							"doctype": "%s",
							"mime": "text/plain",
							"values": ["%s"]
						}]
					}
				}
			}`, consts.Sharings, consts.Files, fileID))).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		obj.Path("$.data.attributes.drive_root_type").String().IsEqual("file")
		obj.Path("$.data.attributes.rules[0].mime").String().IsEqual("application/octet-stream")
	})

	t.Run("LegacyDriveCreationClearsDirectoryRuleMime", func(t *testing.T) {
		eA, _, _ := env.createClients(t)
		dirID := createRootDirectory(t, eA, "LegacyDirectoryDriveWithMime", env.acmeToken)

		obj := eA.POST("/sharings/").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"description": "Legacy directory-root shared drive",
						"drive": true,
						"drive_root_type": "directory",
						"rules": [{
							"title": "LegacyDirectoryDriveWithMime",
							"doctype": "%s",
							"mime": "evil/foo",
							"values": ["%s"]
						}]
					}
				}
			}`, consts.Sharings, consts.Files, dirID))).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		obj.Path("$.data.attributes.drive_root_type").String().IsEqual("directory")
		obj.Path("$.data.attributes.rules[0]").Object().NotContainsKey("mime")
	})

	t.Run("LegacyDriveCreationCanonicalizesExplicitRootType", func(t *testing.T) {
		eA, _, _ := env.createClients(t)
		fileID := createFile(t, eA, "", "LegacyCanonicalDriveFile.txt", env.acmeToken)

		obj := eA.POST("/sharings/").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"description": "Legacy canonical file-root shared drive",
						"drive": true,
						"drive_root_type": "directory",
						"rules": [{
							"title": "LegacyCanonicalDriveFile.txt",
							"doctype": "%s",
							"values": ["%s"]
						}]
					}
				}
			}`, consts.Sharings, consts.Files, fileID))).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		obj.Path("$.data.attributes.drive_root_type").String().IsEqual("file")
		obj.Path("$.data.attributes.rules[0].mime").String().IsEqual("text/plain")
	})
}

func TestOrgDriveFlag(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	const orgSlug = "org-slug"

	env := setupSharedDrivesEnvWithOwnerOptions(t, &lifecycle.Options{
		Domain:     orgSlug + ".example.net",
		OrgID:      orgSlug,
		Email:      "owner@example.net",
		PublicName: "Owner",
	})
	eOwner, _, _ := env.createClients(t)
	folderID := createRootDirectory(t, eOwner, "OrgDriveRoot", env.acmeToken)
	recipientContact := createContact(t, env.acme, "Betty OrgDrive", "betty-orgdrive@example.net")

	obj := eOwner.POST("/sharings/drives").
		WithHeader("Authorization", "Bearer "+env.acmeToken).
		WithHeader("Content-Type", "application/vnd.api+json").
		WithBytes([]byte(fmt.Sprintf(`{
			"data": {
				"type": "%s",
				"attributes": {
					"description": "Organization drive",
					"folder_id": "%s"
				},
				"relationships": {
					"recipients": {
						"data": [{"id": "%s", "type": "%s"}]
					}
				}
			}
		}`, consts.Sharings, folderID, recipientContact.ID(), consts.Contacts))).
		Expect().Status(201).
		JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object()

	sharingID := obj.Path("$.data.id").String().NotEmpty().Raw()
	attrs := obj.Path("$.data.attributes").Object()
	attrs.Value("drive").Boolean().IsTrue()
	attrs.Value("org_drive").Boolean().IsTrue()

	getOrgDriveFlag := func(baseURL, token string) (bool, error) {
		u, err := url.Parse(baseURL)
		if err != nil {
			return false, err
		}
		res, err := request.Req(&request.Options{
			Method: http.MethodGet,
			Scheme: u.Scheme,
			Domain: u.Host,
			Path:   "/sharings/" + sharingID,
			Headers: request.Headers{
				echo.HeaderAuthorization: "Bearer " + token,
				echo.HeaderAccept:        "application/vnd.api+json",
			},
		})
		if err != nil {
			return false, err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return false, fmt.Errorf("unexpected status: %d", res.StatusCode)
		}

		var payload struct {
			Data struct {
				Attributes struct {
					OrgDrive bool `json:"org_drive"`
				} `json:"attributes"`
			} `json:"data"`
		}
		if err := json.NewDecoder(res.Body).Decode(&payload); err != nil {
			return false, err
		}
		return payload.Data.Attributes.OrgDrive, nil
	}

	ownerOrgDrive, err := getOrgDriveFlag(env.tsA.URL, env.acmeToken)
	require.NoError(t, err)
	require.True(t, ownerOrgDrive)

	acceptSharedDrive(t, env.acme, env.betty, "Betty OrgDrive", env.tsA.URL, env.tsB.URL, sharingID)

	require.Eventually(t, func() bool {
		recipientOrgDrive, err := getOrgDriveFlag(env.tsB.URL, env.bettyToken)
		return err == nil && recipientOrgDrive
	}, 10*time.Second, 200*time.Millisecond, "recipient sharing should preserve org_drive")

	eOwner.DELETE("/sharings/"+sharingID+"/recipients/1").
		WithHeader("Authorization", "Bearer "+env.acmeToken).
		Expect().Status(http.StatusNoContent)

	var revoked sharing.Sharing
	require.Eventually(t, func() bool {
		if err := couchdb.GetDoc(env.acme, consts.Sharings, sharingID, &revoked); err != nil {
			return false
		}
		return revoked.OrgDrive && revoked.Active
	}, 5*time.Second, 100*time.Millisecond, "owner org-drive sharing should remain active after revoking its last recipient")
	require.Len(t, revoked.Members, 2)
	assert.Equal(t, sharing.MemberStatusRevoked, revoked.Members[1].Status)

	listObj := eOwner.GET("/sharings/drives").
		WithHeader("Authorization", "Bearer "+env.acmeToken).
		Expect().Status(http.StatusOK).
		JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object()
	found := false
	for _, item := range listObj.Path("$.data").Array().Iter() {
		if item.Object().Value("id").String().Raw() == sharingID {
			found = true
			break
		}
	}
	require.True(t, found, "empty org drive should remain listed for its owner")

	dir, err := env.acme.VFS().DirByID(folderID)
	require.NoError(t, err)
	require.Contains(t, dir.ReferencedBy, couchdb.DocReference{
		ID:   sharingID,
		Type: consts.Sharings,
	})

	eOwner.POST("/sharings/"+sharingID+"/recipients").
		WithHeader("Authorization", "Bearer "+env.acmeToken).
		WithHeader("Content-Type", jsonAPIContentType).
		WithBytes(makeAddRecipientsPayload(t, sharingID, "recipients", recipientContact.ID())).
		Expect().Status(http.StatusOK)

	readded, err := sharing.FindSharing(env.acme, sharingID)
	require.NoError(t, err)
	require.Len(t, readded.Credentials, 1)
	require.NotEmpty(t, readded.Credentials[0].State)

	eRecipient := newSharingExpect(t, env.tsB.URL)
	csrfToken := loginSharingRecipient(t, eRecipient)
	authorizeLink := eOwner.GET("/sharings/"+sharingID+"/discovery").
		WithQuery("state", readded.Credentials[0].State).
		WithRedirectPolicy(httpexpect.DontFollowRedirects).
		Expect().Status(http.StatusFound).
		Header("Location").NotEmpty().Raw()
	FakeOwnerInstanceForSharing(t, env.betty, env.tsA.URL, sharingID)
	submitSharingAuthorize(t, eRecipient, authorizeLink, sharingID, csrfToken)

	waitForDriveSharingReadyOnOwner(t, eOwner, env.acmeToken, sharingID)
	waitForDriveSharingActiveOnRecipient(t, env.betty, sharingID)
}

func TestSharedDriveTrashAttribution(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	_, eB, _ := env.createClients(t)

	publicName, err := env.betty.SettingsPublicName()
	require.NoError(t, err)

	obj := eB.DELETE("/sharings/drives/"+env.firstSharingID+"/"+env.checklistID).
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		Expect().Status(200).
		JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object()

	obj.Path("$.data.attributes.trashed").Boolean().True()
	fcm := obj.Path("$.data.attributes.cozyMetadata").Object()
	trashedAt := fcm.Value("trashedAt").String().NotEmpty().Raw()
	trashedBy := fcm.Value("trashedBy").Object()
	trashedByKind := trashedBy.Value("kind").String().NotEmpty().Raw()
	trashedByDisplayName := trashedBy.Value("displayName").String().NotEmpty().Raw()
	trashedByDomain := trashedBy.Value("domain").String().NotEmpty().Raw()
	require.Equal(t, vfs.TrashedByKindMember, trashedByKind)
	require.Equal(t, publicName, trashedByDisplayName)

	type filePayload struct {
		Data struct {
			Attributes struct {
				Trashed      bool `json:"trashed"`
				CozyMetadata struct {
					TrashedAt string `json:"trashedAt"`
					TrashedBy struct {
						Kind        string `json:"kind"`
						DisplayName string `json:"displayName"`
						Domain      string `json:"domain"`
					} `json:"trashedBy"`
				} `json:"cozyMetadata"`
			} `json:"attributes"`
		} `json:"data"`
	}

	getFilePayload := func(baseURL, token, requestPath string) (*filePayload, error) {
		u, err := url.Parse(baseURL)
		if err != nil {
			return nil, err
		}
		res, err := request.Req(&request.Options{
			Method: http.MethodGet,
			Scheme: u.Scheme,
			Domain: u.Host,
			Path:   requestPath,
			Headers: request.Headers{
				echo.HeaderAuthorization: "Bearer " + token,
				echo.HeaderAccept:        "application/vnd.api+json",
			},
		})
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("unexpected status: %d", res.StatusCode)
		}
		var payload filePayload
		if err := json.NewDecoder(res.Body).Decode(&payload); err != nil {
			return nil, err
		}
		return &payload, nil
	}

	require.Eventually(t, func() bool {
		payload, err := getFilePayload(env.tsA.URL, env.acmeToken, "/files/"+env.checklistID)
		if err != nil {
			return false
		}
		return payload.Data.Attributes.Trashed &&
			payload.Data.Attributes.CozyMetadata.TrashedAt == trashedAt &&
			payload.Data.Attributes.CozyMetadata.TrashedBy.Kind == trashedByKind &&
			payload.Data.Attributes.CozyMetadata.TrashedBy.DisplayName == trashedByDisplayName &&
			payload.Data.Attributes.CozyMetadata.TrashedBy.Domain == trashedByDomain
	}, 10*time.Second, 200*time.Millisecond, "owner should receive recipient trash attribution")
}

func TestFileRootSharedDriveReadRoutes(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDriveParticipants(t, nil)

	t.Run("HeadGetAndDownloadRootFile", func(t *testing.T) {
		eA, eB, _ := env.createClients(t)

		rootFileID := createFile(t, eA, "", "SharedDriveRootFile.txt", env.acmeToken)
		sharingID, _ := createFileRootSharedDrive(
			t,
			env.acme,
			env.acmeToken,
			env.tsA.URL,
			rootFileID,
			"File-root shared drive",
			[]RecipientInfo{{Name: "Betty", Email: "betty@example.net", ReadOnly: false}},
		)
		acceptSharedDriveForBetty(t, env.acme, env.betty, env.tsA.URL, env.tsB.URL, sharingID)
		unrelatedFileID := createFile(t, eA, "", "OutsideFile.txt", env.acmeToken)

		eA.HEAD("/sharings/drives/"+sharingID+"/"+rootFileID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(200)

		obj := eB.GET("/sharings/drives/"+sharingID+"/"+rootFileID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		obj.Path("$.data.id").String().IsEqual(rootFileID)
		obj.Path("$.data.type").String().IsEqual(consts.Files)
		obj.Path("$.data.attributes.name").String().IsEqual("SharedDriveRootFile.txt")

		res := eB.GET("/sharings/drives/"+sharingID+"/download/"+rootFileID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200)
		res.Header("Content-Disposition").IsEqual(`inline; filename="SharedDriveRootFile.txt"`)
		res.Body().IsEqual("foo")

		related := eB.POST("/sharings/drives/"+sharingID+"/downloads").
			WithQuery("Id", rootFileID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.links.related").String().NotEmpty().Raw()

		eB.GET(related).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200).
			Body().IsEqual("foo")

		eB.GET("/sharings/drives/"+sharingID+"/"+unrelatedFileID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(404)

		eB.GET("/sharings/drives/"+sharingID+"/download/"+unrelatedFileID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(404)
	})

	t.Run("OpenNoteRootFile", func(t *testing.T) {
		eA, eB, _ := env.createClients(t)

		noteObj := eA.POST("/notes").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
				"data": {
					"type": "io.cozy.notes.documents",
					"attributes": {
						"title": "Root Note",
						"schema": {
							"nodes": [
								["doc", { "content": "block+" }],
								["paragraph", { "content": "inline*", "group": "block" }],
								["text", { "group": "inline" }]
							],
							"marks": [],
							"topNode": "doc"
						}
					}
				}
			}`)).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		noteID := noteObj.Value("data").Object().Value("id").String().Raw()
		sharingID, _ := createFileRootSharedDrive(
			t,
			env.acme,
			env.acmeToken,
			env.tsA.URL,
			noteID,
			"Note-backed drive",
			[]RecipientInfo{{Name: "Betty", Email: "betty@example.net", ReadOnly: false}},
		)
		acceptSharedDriveForBetty(t, env.acme, env.betty, env.tsA.URL, env.tsB.URL, sharingID)

		obj := eB.GET("/sharings/drives/"+sharingID+"/notes/"+noteID+"/open").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		obj.Path("$.data.type").String().IsEqual(consts.NotesURL)
		obj.Path("$.data.id").String().IsEqual(noteID)
		obj.Path("$.data.attributes.note_id").String().IsEqual(noteID)
		obj.Path("$.data.attributes.sharecode").String().NotEmpty()
	})
}

func TestSharedDriveFileVersionDeletion(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, eB, eD := env.createClients(t)

	eB.PUT("/sharings/drives/"+env.firstSharingID+"/"+env.checklistID).
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		WithHeader("Content-Type", "text/plain").
		WithBytes([]byte("bar")).
		Expect().Status(200)

	versionID := eA.GET("/files/"+env.checklistID).
		WithHeader("Authorization", "Bearer "+env.acmeToken).
		Expect().Status(200).
		JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object().Path("$.data.relationships.old_versions.data[0].id").
		String().NotEmpty().Raw()

	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, env.firstSharingID)

	eD.DELETE("/sharings/drives/"+env.firstSharingID+"/"+versionID).
		WithHeader("Authorization", "Bearer "+env.daveToken).
		Expect().Status(403)

	eB.GET("/sharings/drives/"+env.firstSharingID+"/download/"+versionID).
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		Expect().Status(200).
		Body().IsEqual("foo")

	eB.DELETE("/sharings/drives/"+env.firstSharingID+"/"+versionID).
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		Expect().Status(204)

	eB.GET("/sharings/drives/"+env.firstSharingID+"/download/"+versionID).
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		Expect().Status(404)

	eB.GET("/sharings/drives/"+env.firstSharingID+"/download/"+env.checklistID).
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		Expect().Status(200).
		Body().IsEqual("bar")
}

func TestFileRootSharedDriveMutationRoutes(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDriveParticipants(t, nil)

	t.Run("MutateRootFile", func(t *testing.T) {
		eA, eB, _ := env.createClients(t)

		rootFileID := createFile(t, eA, "", "MutableRoot.txt", env.acmeToken)
		outsideDirID := createRootDirectory(t, eA, "OutsidePatchTarget", env.acmeToken)
		sharingID, _ := createFileRootSharedDrive(
			t,
			env.acme,
			env.acmeToken,
			env.tsA.URL,
			rootFileID,
			"Mutable file-root shared drive",
			[]RecipientInfo{{Name: "Betty", Email: "betty@example.net", ReadOnly: false}},
		)
		acceptSharedDriveForBetty(t, env.acme, env.betty, env.tsA.URL, env.tsB.URL, sharingID)

		eB.PUT("/sharings/drives/"+sharingID+"/"+rootFileID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithHeader("Content-Type", "text/plain").
			WithBytes([]byte("bar")).
			Expect().Status(200)

		eB.GET("/sharings/drives/"+sharingID+"/download/"+rootFileID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200).
			Body().IsEqual("bar")

		versioned := eB.POST("/sharings/drives/"+sharingID+"/"+rootFileID+"/versions").
			WithQuery("Tags", "checkpoint").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
					"data": {
						"type": "io.cozy.files.metadata",
						"attributes": {
							"label": "root-version"
						}
					}
				}`)).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		versionedAttrs := versioned.Path("$.data.attributes").Object()
		versionedTags := versionedAttrs.Value("tags").Array()
		versionedTags.Length().Equal(1)
		versionedTags.First().String().IsEqual("checkpoint")
		versionedAttrs.Value("metadata").Object().ValueEqual("label", "root-version")

		eB.GET("/sharings/drives/"+sharingID+"/download/"+rootFileID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200).
			Body().IsEqual("bar")

		patched := eB.PATCH("/sharings/drives/"+sharingID+"/"+rootFileID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
				"data": {
					"type": "io.cozy.files",
					"id": "` + rootFileID + `",
					"attributes": {
						"name": "RenamedRoot.txt",
						"cozyMetadata": {
							"favorite": true
						}
					}
				}
			}`)).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		patched.Path("$.data.attributes.name").String().IsEqual("RenamedRoot.txt")
		patched.Path("$.data.attributes.cozyMetadata.favorite").Boolean().True()
		require.Eventually(t, func() bool {
			ownerSharing, err := sharing.FindSharing(env.acme, sharingID)
			if err != nil || ownerSharing.Description != "RenamedRoot.txt" ||
				len(ownerSharing.Rules) == 0 || ownerSharing.Rules[0].Title != "RenamedRoot.txt" {
				return false
			}
			recipientSharing, err := sharing.FindSharing(env.betty, sharingID)
			if err != nil {
				return false
			}
			return recipientSharing.Description == "RenamedRoot.txt" &&
				len(recipientSharing.Rules) > 0 && recipientSharing.Rules[0].Title == "RenamedRoot.txt"
		}, 5*time.Second, 50*time.Millisecond)

		eB.PATCH("/sharings/drives/"+sharingID+"/"+rootFileID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
				"data": {
					"type": "io.cozy.files",
					"id": "` + rootFileID + `",
					"attributes": {
						"dir_id": "` + outsideDirID + `"
					}
				}
			}`)).
			Expect().Status(422)

		// Only the owner can trash the root of a drive, file-root included.
		eB.DELETE("/sharings/drives/"+sharingID+"/"+rootFileID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(403)
	})

	t.Run("OwnerCanRenameFileRootViaFilesPatch", func(t *testing.T) {
		eA, _, _ := env.createClients(t)

		rootFileID := createFile(t, eA, "", "OwnerRenamedRoot.txt", env.acmeToken)
		sharingID, _ := createFileRootSharedDrive(
			t,
			env.acme,
			env.acmeToken,
			env.tsA.URL,
			rootFileID,
			"Owner file-root shared drive",
			[]RecipientInfo{{Name: "Betty", Email: "betty@example.net", ReadOnly: false}},
		)
		acceptSharedDriveForBetty(t, env.acme, env.betty, env.tsA.URL, env.tsB.URL, sharingID)

		newDriveName := testify(t, "Owner renamed file-root via files patch")

		renamed := eA.PATCH("/files/"+rootFileID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
				"data": {
					"type": "io.cozy.files",
					"id": "` + rootFileID + `",
					"attributes": {
						"name": "` + newDriveName + `"
					}
				}
			}`)).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()
		renamed.Path("$.data.attributes.name").String().IsEqual(newDriveName)

		require.Eventually(t, func() bool {
			s, err := sharing.FindSharing(env.betty, sharingID)
			if err != nil {
				return false
			}
			return s.Description == newDriveName &&
				len(s.Rules) > 0 && s.Rules[0].Title == newDriveName
		}, 5*time.Second, 50*time.Millisecond)
	})

	t.Run("DeletingRootFileRevokesRecipient", func(t *testing.T) {
		eA, eB, _ := env.createClients(t)

		rootFileID := createFile(t, eA, "", "DestroyableRoot.txt", env.acmeToken)
		sharingID, _ := createFileRootSharedDrive(
			t,
			env.acme,
			env.acmeToken,
			env.tsA.URL,
			rootFileID,
			"Destroyable file-root shared drive",
			[]RecipientInfo{{Name: "Betty", Email: "betty@example.net", ReadOnly: false}},
		)
		acceptSharedDriveForBetty(t, env.acme, env.betty, env.tsA.URL, env.tsB.URL, sharingID)

		eA.DELETE("/sharings/drives/"+sharingID+"/"+rootFileID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(200)

		require.Eventually(t, func() bool {
			s, err := sharing.FindSharing(env.betty, sharingID)
			return err == nil && !s.Active
		}, 5*time.Second, 50*time.Millisecond)

		eB.DELETE("/sharings/drives/"+sharingID+"/trash/"+rootFileID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(403)
	})

	t.Run("RejectDirectoryOnlyRoutes", func(t *testing.T) {
		eA, eB, _ := env.createClients(t)

		rootFileID := createFile(t, eA, "", "UnsupportedRoutesRoot.txt", env.acmeToken)
		sharingID, _ := createFileRootSharedDrive(
			t,
			env.acme,
			env.acmeToken,
			env.tsA.URL,
			rootFileID,
			"Unsupported routes file-root shared drive",
			[]RecipientInfo{{Name: "Betty", Email: "betty@example.net", ReadOnly: false}},
		)
		acceptSharedDriveForBetty(t, env.acme, env.betty, env.tsA.URL, env.tsB.URL, sharingID)

		eB.GET("/sharings/drives/"+sharingID+"/metadata").
			WithQuery("Path", "/UnsupportedRoutesRoot.txt").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().
			Path("$.data.attributes.type").String().IsEqual("file")

		eB.GET("/sharings/drives/"+sharingID+"/"+rootFileID+"/size").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(422)

		eB.POST("/sharings/drives/"+sharingID+"/"+rootFileID).
			WithQuery("Name", "Child.txt").
			WithQuery("Type", "file").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithHeader("Content-Type", "text/plain").
			WithBytes([]byte("child")).
			Expect().Status(422)

		eB.POST("/sharings/drives/"+sharingID+"/upload/metadata").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
				"data": {
					"type": "io.cozy.files.metadata",
					"attributes": {
						"device-id": "123456789"
					}
				}
			}`)).
			Expect().Status(422)

		eB.POST("/sharings/drives/"+sharingID+"/archive").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(422)

		eB.POST("/sharings/drives/"+sharingID+"/"+rootFileID+"/copy").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(422)

		eB.POST("/sharings/drives/"+sharingID+"/notes").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
				"data": {
					"type": "io.cozy.notes.documents",
					"attributes": {
						"title": "Should Fail"
					}
				}
			}`)).
			Expect().Status(422)
	})
}

func TestSharedDriveDownload(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)

	t.Run("DirectDownload", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		res := eB.GET("/sharings/drives/"+env.firstSharingID+"/download/"+env.checklistID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200)

		res.Header("Content-Disposition").HasPrefix("inline")
		res.Header("Content-Disposition").Contains("Checklist.txt")
		res.Header("Content-Type").IsEqual("text/plain")
		res.Header("Etag").NotEmpty()
		res.Header("Content-Length").IsEqual("3")
		res.Body().IsEqual("foo")
	})

	t.Run("TwoStepDownload", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		// Create download link
		related := eB.POST("/sharings/drives/"+env.firstSharingID+"/downloads").
			WithQuery("Id", env.checklistID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.links.related").String().NotEmpty().Raw()

		// Download inline
		res := eB.GET(related).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200)
		res.Header("Content-Disposition").IsEqual(`inline; filename="Checklist.txt"`)

		// Download as attachment
		res = eB.GET(related).
			WithQuery("Dl", "1").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200)
		res.Header("Content-Disposition").IsEqual(`attachment; filename="Checklist.txt"`)
	})

	t.Run("DownloadNonExistent", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		eB.GET("/sharings/drives/"+env.firstSharingID+"/download/nonexistent").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(404)
	})

	t.Run("DownloadWithoutAuth", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		eB.GET("/sharings/drives/" + env.firstSharingID + "/download/" + env.checklistID).
			Expect().Status(401)
	})
}

func TestSharedDriveProxyPreservesEscapedPath(t *testing.T) {
	if testing.Short() {
		t.Skip("the recipient instance requires CouchDB")
	}
	env := setupSharedDrivesEnv(t)
	owner := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Received-Path", r.URL.EscapedPath())
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(owner.Close)
	FakeOwnerInstanceForSharing(t, env.betty, owner.URL, env.firstSharingID)

	path := "/sharings/drives/" + env.firstSharingID + "/downloads/link/reports%2Fjune.txt"
	_, recipient, _ := env.createClients(t)
	recipient.GET("").WithURL(env.tsB.URL + path).
		Expect().Status(http.StatusNoContent).
		Header("X-Received-Path").IsEqual(path)
}

func TestSharedDriveProxyRefusesPrivateOwnerAddress(t *testing.T) {
	if testing.Short() {
		t.Skip("the recipient instance requires CouchDB")
	}
	env := setupSharedDrivesEnv(t)
	hits := make(chan string, 2)
	internal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits <- r.URL.Path
	}))
	t.Cleanup(internal.Close)
	FakeOwnerInstanceForSharing(t, env.betty, internal.URL, env.firstSharingID)
	// Outside dev mode, safehttp refuses the loopback address of the test server
	build.BuildMode = build.ModeProd
	t.Cleanup(func() { build.BuildMode = build.ModeDev })

	t.Run("HTTP", func(t *testing.T) {
		_, eB, _ := env.createClients(t)
		eB.GET("/sharings/drives/"+env.firstSharingID+"/_changes").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(http.StatusBadGateway)
		assert.Empty(t, hits, "the proxy reached the loopback address")
	})

	t.Run("Realtime", func(t *testing.T) {
		_, eB, _ := env.createClients(t)
		ws := eB.GET("/sharings/drives/" + env.firstSharingID + "/realtime").
			WithWebsocketUpgrade().
			Expect().Status(http.StatusSwitchingProtocols).
			Websocket()
		defer ws.Disconnect()
		ws.WriteText(fmt.Sprintf(`{"method": "AUTH", "payload": %q}`, env.bettyToken))
		waitForGoroutine(t, "sharings.wsProxy", false, "the proxy has not tried the owner")
		assert.Empty(t, hits, "the proxy reached the loopback address")
	})
}

func TestSharedDriveShortcut(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, eB, _ := env.createClients(t)

	targetURL := "https://photos.example.net/#/photos/shortcut-target"
	shortcutID := createShortcut(t, eA, env.meetingsDirID, "Open photo.url", env.acmeToken, targetURL)

	_, err := env.betty.VFS().FileByID(shortcutID)
	require.Error(t, err)
	require.True(t, os.IsNotExist(err), "shortcut should only exist on the owner instance")

	t.Run("JSON", func(t *testing.T) {
		obj := eB.GET("/sharings/drives/"+env.firstSharingID+"/shortcuts/"+shortcutID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithHeader("Accept", "application/json").
			Expect().Status(http.StatusOK).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		data := obj.Value("data").Object()
		data.Value("type").String().IsEqual(consts.FilesShortcuts)
		data.Value("id").String().IsEqual(shortcutID)

		attrs := data.Value("attributes").Object()
		attrs.Value("name").String().IsEqual("Open photo.url")
		attrs.Value("dir_id").String().IsEqual(env.meetingsDirID)
		attrs.Value("url").String().IsEqual(targetURL)
	})

	t.Run("Redirect", func(t *testing.T) {
		eB.GET("/sharings/drives/"+env.firstSharingID+"/shortcuts/"+shortcutID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithHeader("Accept", "text/html").
			WithRedirectPolicy(httpexpect.DontFollowRedirects).
			Expect().Status(http.StatusSeeOther).
			Header("Location").IsEqual(targetURL)
	})

	t.Run("WithoutAuth", func(t *testing.T) {
		eB.GET("/sharings/drives/"+env.firstSharingID+"/shortcuts/"+shortcutID).
			WithHeader("Accept", "application/json").
			Expect().Status(http.StatusUnauthorized)
	})
}

func TestSharedDriveArchiveDownload(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)

	t.Run("ArchiveMultipleFiles", func(t *testing.T) {
		eA, eB, _ := env.createClients(t)

		// Create a second file in the meetings directory (owned by ACME, shared to Betty)
		file2ID := createFile(t, eA, env.meetingsDirID, "Notes.txt", env.acmeToken)

		// Betty (recipient) creates an archive link for the two files
		body := fmt.Sprintf(`{"data":{"attributes":{"ids":[%q,%q]}}}`, env.checklistID, file2ID)
		related := eB.POST("/sharings/drives/"+env.firstSharingID+"/archive").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(body)).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.links.related").String().NotEmpty().Raw()

		// The returned link must point to the shared drive archive endpoint, not /files/archive
		require.Contains(t, related, "/sharings/drives/"+env.firstSharingID+"/archive/")

		// Download the zip — Betty's token is enough (needsAuth=false for the GET)
		resp := eB.GET(related).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200)
		resp.Header("Content-Disposition").Contains(`attachment; filename="archive.zip"`)

		// Verify zip contains exactly the two requested files (archive/<filename>)
		zipBytes := []byte(resp.Body().Raw())
		z, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
		require.NoError(t, err)
		var names []string
		for _, f := range z.File {
			names = append(names, f.Name)
		}
		require.Contains(t, names, "archive/Checklist.txt")
		require.Contains(t, names, "archive/Notes.txt")
	})

	t.Run("ArchiveFolder", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		// Betty (recipient) creates an archive link for the whole meetings folder
		body := fmt.Sprintf(`{"data":{"attributes":{"ids":[%q]}}}`, env.meetingsDirID)
		related := eB.POST("/sharings/drives/"+env.firstSharingID+"/archive").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(body)).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.links.related").String().NotEmpty().Raw()

		// The returned link must point to the shared drive archive endpoint
		require.Contains(t, related, "/sharings/drives/"+env.firstSharingID+"/archive/")

		// Download the zip — the folder and its contents are zipped on-the-fly
		resp := eB.GET(related).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200)
		resp.Header("Content-Disposition").Contains(`attachment; filename="archive.zip"`)

		// Verify zip contains the folder entry and the file nested inside it
		// (archive/<FolderName>/ and archive/<FolderName>/<file>)
		zipBytes := []byte(resp.Body().Raw())
		z, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
		require.NoError(t, err)
		var names []string
		for _, f := range z.File {
			names = append(names, f.Name)
		}
		require.Contains(t, names, "archive/Meetings/")
		require.Contains(t, names, "archive/Meetings/Checklist.txt")
	})
}

func TestSharedDriveFileCopy(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)

	t.Run("CanCopySharedFile", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		// Copy without name
		attrs := eB.POST("/sharings/drives/"+env.firstSharingID+"/"+env.checklistID+"/copy").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithBytes([]byte("")).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().
			Path("$.data.attributes").Object()

		attrs.Value("name").String().IsEqual("Checklist (copy).txt")
		attrs.Value("driveId").String().IsEqual(env.firstSharingID)
	})

	t.Run("CopyWithSameName", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		eB.POST("/sharings/drives/"+env.firstSharingID+"/"+env.checklistID+"/copy").
			WithQuery("Name", "Checklist.txt").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithBytes([]byte("")).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().
			Path("$.data.attributes.name").String().Contains("(")
	})

	t.Run("CopyWithCustomName", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		eB.POST("/sharings/drives/"+env.firstSharingID+"/"+env.checklistID+"/copy").
			WithQuery("Name", "MyCustomCopy.txt").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithBytes([]byte("")).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().
			Path("$.data.attributes.name").String().IsEqual("MyCustomCopy.txt")
	})

	t.Run("CannotCopyWithIllegalName", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		for _, name := range []string{"../escaped.txt", "sub/escaped.txt", ".."} {
			eB.POST("/sharings/drives/"+env.firstSharingID+"/"+env.checklistID+"/copy").
				WithQuery("Name", name).
				WithHeader("Authorization", "Bearer "+env.bettyToken).
				WithBytes([]byte("")).
				Expect().Status(422)
		}
	})

	t.Run("CannotCopyUnsharedFile", func(t *testing.T) {
		eA, eB, _ := env.createClients(t)

		// Create a file outside the shared drive
		nonSharedID := createFile(t, eA, env.outsideOfShareID, "NotShared.txt", env.acmeToken)

		eB.POST("/sharings/drives/"+env.firstSharingID+"/"+nonSharedID+"/copy").
			WithHeader("Content-Type", "text/plain").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithBytes([]byte("")).
			Expect().Status(404)
	})

	t.Run("CannotCopyFileOfAnotherSharing", func(t *testing.T) {
		eA, eB, _ := env.createClients(t)
		drive, err := sharing.FindSharing(env.acme, env.firstSharingID)
		require.NoError(t, err)
		betty := drive.Members[1]
		require.Equal(t, "betty@example.net", betty.Email)

		// The member is found in the other sharing by email, or by the address
		// that moved sets, but the token of the drive gives no access to it.
		for name, match := range map[string]sharing.Member{
			"Email":    {Email: betty.Email},
			"Instance": {Instance: betty.Instance},
		} {
			rootID := createRootDirectory(t, eA, "Other sharing by "+name, env.acmeToken)
			other := createTestSharing(t, env.acme, rootID, true)
			other.Members[1].Email, other.Members[1].Instance = match.Email, match.Instance
			require.NoError(t, couchdb.UpdateDoc(env.acme, other))
			fileID := createFile(t, eA, rootID, "OtherSharing"+name+".txt", env.acmeToken)

			eB.POST("/sharings/drives/"+env.firstSharingID+"/"+fileID+"/copy").
				WithQuery("DirID", env.productDirID).
				WithHeader("Authorization", "Bearer "+env.bettyToken).
				WithBytes([]byte("")).
				Expect().Status(403)
		}
		eA.GET("/files/"+env.productDirID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(200).
			Body().NotContains("OtherSharing")
	})

	t.Run("ShareByLinkCannotCopyFileOutsideOfIt", func(t *testing.T) {
		eA, _, _ := env.createClients(t)

		// A link that can write in Product, but not read Meetings.
		payload := makeSharedDrivePermissionPayloadWithVerbs(t, consts.Files,
			[]string{env.productDirID}, []string{"GET", "POST"}, nil)
		_, attrs := createSharedDrivePermission(t, eA, env.firstSharingID, env.acmeToken, "link", "", payload)
		code := attrs.Value("codes").Object().Value("link").String().NotEmpty().Raw()

		eA.POST("/sharings/drives/"+env.firstSharingID+"/"+env.checklistID+"/copy").
			WithQuery("DirID", env.productDirID).
			WithQuery("Name", "CopiedByLink.txt").
			WithHeader("Authorization", "Bearer "+code).
			WithBytes([]byte("")).
			Expect().Status(403)
		eA.GET("/files/"+env.productDirID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(200).
			Body().NotContains("CopiedByLink")
	})
}

func TestSharedDriveMetadata(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)

	t.Run("GetMetadataByPath", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		// GET metadata request with file path (path includes root dir name)
		filePath := "/" + env.rootDirName + "/Meetings/Checklist.txt"
		obj := eB.GET("/sharings/drives/"+env.firstSharingID+"/metadata").
			WithQuery("Path", filePath).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		data := obj.Value("data").Object()
		data.Value("type").String().IsEqual("io.cozy.files")
		data.Value("id").String().IsEqual(env.checklistID)
		attrs := data.Value("attributes").Object()
		attrs.Value("type").String().IsEqual("file")
		attrs.Value("name").String().IsEqual("Checklist.txt")
	})

	t.Run("GetMetadataByDirectoryPath", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		// Path includes root dir name
		dirPath := "/" + env.rootDirName + "/Meetings"
		obj := eB.GET("/sharings/drives/"+env.firstSharingID+"/metadata").
			WithQuery("Path", dirPath).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		data := obj.Value("data").Object()
		data.Value("type").String().IsEqual("io.cozy.files")
		data.Value("id").String().IsEqual(env.meetingsDirID)
		attrs := data.Value("attributes").Object()
		attrs.Value("type").String().IsEqual("directory")
		attrs.Value("name").String().IsEqual("Meetings")
	})

	t.Run("GetMetadataNonExistent", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		nonExistentPath := "/" + env.rootDirName + "/NonExistent"
		eB.GET("/sharings/drives/"+env.firstSharingID+"/metadata").
			WithQuery("Path", nonExistentPath).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(404)
	})

	t.Run("GetMetadataWithoutPath", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		eB.GET("/sharings/drives/"+env.firstSharingID+"/metadata").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(400)
	})

	t.Run("GetMetadataWithoutAuth", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		filePath := "/" + env.rootDirName + "/Meetings/Checklist.txt"
		eB.GET("/sharings/drives/"+env.firstSharingID+"/metadata").
			WithQuery("Path", filePath).
			Expect().Status(401)
	})

	t.Run("GetDirSize", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		obj := eB.GET("/sharings/drives/"+env.firstSharingID+"/"+env.firstRootDirID+"/size").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithHeader("Accept", "application/vnd.api+json").
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		data := obj.Value("data").Object()
		data.Value("id").IsEqual(env.firstRootDirID)
		data.Value("type").IsEqual("io.cozy.files.sizes")
		// Size should be at least 3 bytes (from Checklist.txt)
		data.Value("attributes").Object().Value("size").NotNull()
		data.Value("attributes").Object().Value("files_count").Number().Gt(0)
	})

	t.Run("MoveFileWithinDrive", func(t *testing.T) {
		eA, eB, _ := env.createClients(t)

		// Create a file to move
		fileID := createFile(t, eA, env.meetingsDirID, "FileToMove.txt", env.acmeToken)

		// Move the file to product directory
		movedFile := eB.PATCH("/sharings/drives/"+env.firstSharingID+"/"+fileID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
				"data": {
					"type": "io.cozy.files",
					"id": "` + fileID + `",
					"attributes": {
						"dir_id": "` + env.productDirID + `"
					}
				}
			}`)).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		movedFile.Path("$.data.attributes.dir_id").String().IsEqual(env.productDirID)
	})

	t.Run("CannotMoveRootDirectory", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		eB.PATCH("/sharings/drives/"+env.firstSharingID+"/"+env.firstRootDirID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
				"data": {
					"type": "io.cozy.files",
					"id": "` + env.firstRootDirID + `",
					"attributes": {
						"dir_id": "` + env.productDirID + `"
					}
				}
			}`)).
			Expect().Status(422)
	})

	t.Run("CannotMoveFileOutsideDrive", func(t *testing.T) {
		eA, eB, _ := env.createClients(t)

		// Create a file to attempt moving outside
		fileID := createFile(t, eA, env.meetingsDirID, "CannotMoveOut.txt", env.acmeToken)

		// Attempt to move outside the shared drive - should fail
		eB.PATCH("/sharings/drives/"+env.firstSharingID+"/"+fileID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
				"data": {
					"type": "io.cozy.files",
					"id": "` + fileID + `",
					"attributes": {
						"dir_id": "` + env.outsideOfShareID + `"
					}
				}
			}`)).
			Expect().Status(404)
	})

	t.Run("RenameFile", func(t *testing.T) {
		eA, eB, _ := env.createClients(t)

		// Create a file to rename
		fileID := createFile(t, eA, env.meetingsDirID, "OriginalName.txt", env.acmeToken)

		// Rename the file
		renamed := eB.PATCH("/sharings/drives/"+env.firstSharingID+"/"+fileID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
				"data": {
					"type": "io.cozy.files",
					"id": "` + fileID + `",
					"attributes": {
						"name": "RenamedFile.txt"
					}
				}
			}`)).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		renamed.Path("$.data.attributes.name").String().IsEqual("RenamedFile.txt")
	})

	t.Run("OwnerCanRenameDriveRootViaFilesPatch", func(t *testing.T) {
		eA, _, _ := env.createClients(t)
		newDriveName := testify(t, "Renamed shared drive via files patch")

		renamed := eA.PATCH("/files/"+env.firstRootDirID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
				"data": {
					"type": "io.cozy.files",
					"id": "` + env.firstRootDirID + `",
					"attributes": {
						"name": "` + newDriveName + `"
					}
				}
			}`)).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		renamed.Path("$.data.attributes.name").String().IsEqual(newDriveName)

		require.Eventually(t, func() bool {
			ownerSharing, err := sharing.FindSharing(env.acme, env.firstSharingID)
			if err != nil {
				return false
			}
			if ownerSharing.Description != newDriveName ||
				len(ownerSharing.Rules) == 0 || ownerSharing.Rules[0].Title != newDriveName {
				return false
			}
			recipientSharing, err := sharing.FindSharing(env.betty, env.firstSharingID)
			if err != nil {
				return false
			}
			return recipientSharing.Description == newDriveName &&
				len(recipientSharing.Rules) > 0 && recipientSharing.Rules[0].Title == newDriveName
		}, 5*time.Second, 50*time.Millisecond)
	})

	t.Run("OwnerCanPatchDriveDescription", func(t *testing.T) {
		eA, _, _ := env.createClients(t)
		newDriveName := testify(t, "Renamed shared drive via sharing patch")

		eA.PATCH("/sharings/"+env.firstSharingID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(`{
				"data": {
					"type": "` + consts.Sharings + `",
					"attributes": {
						"description": "` + newDriveName + `"
					}
				}
			}`)).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().
			Path("$.data.attributes.description").String().IsEqual(newDriveName)

		require.Eventually(t, func() bool {
			ownerSharing, err := sharing.FindSharing(env.acme, env.firstSharingID)
			if err != nil {
				return false
			}
			if ownerSharing.Description != newDriveName ||
				len(ownerSharing.Rules) == 0 || ownerSharing.Rules[0].Title != newDriveName {
				return false
			}
			recipientSharing, err := sharing.FindSharing(env.betty, env.firstSharingID)
			if err != nil {
				return false
			}
			return recipientSharing.Description == newDriveName &&
				len(recipientSharing.Rules) > 0 && recipientSharing.Rules[0].Title == newDriveName
		}, 5*time.Second, 50*time.Millisecond)
	})
}

func TestSharedDriveMultipleAccess(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)

	// Create a second shared drive
	secondSharingID, secondRootDirID, _ := createSharedDrive(
		t,
		DriveCreationMethodLegacy,
		env.acme,
		env.acmeToken,
		env.tsA.URL,
		"Second Shared Drive",
		"Another drive for testing",
		nil,
	)
	acceptSharedDriveForBetty(t, env.acme, env.betty, env.tsA.URL, env.tsB.URL, secondSharingID)

	// Create a file in the second drive
	eA, _, _ := env.createClients(t)
	fileID := createFile(t, eA, secondRootDirID, "SecondDriveFile.txt", env.acmeToken)

	t.Run("BettyCanAccessBothDrives", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		// Access first drive
		eB.GET("/sharings/drives/"+env.firstSharingID+"/"+env.checklistID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200)

		// Access second drive
		eB.GET("/sharings/drives/"+secondSharingID+"/"+fileID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200)
	})

	t.Run("ListShowsBothDrives", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		obj := eB.GET("/sharings/drives").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		data := obj.Value("data").Array()
		data.Length().Ge(2) // At least two drives
	})

	t.Run("CannotAccessWrongDrive", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		// Try to access file from first drive using second drive's ID
		eB.GET("/sharings/drives/"+secondSharingID+"/"+env.checklistID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(403)
	})
}

func TestSharedDriveNotes(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)

	t.Run("CreateNoteInSharedDrive", func(t *testing.T) {
		eA, _, _ := env.createClients(t)

		obj := eA.POST("/sharings/drives/"+env.firstSharingID+"/notes").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
				"data": {
					"type": "io.cozy.notes.documents",
					"attributes": {
						"title": "Test Note",
						"dir_id": "` + env.meetingsDirID + `",
						"schema": {
							"nodes": [
								["doc", { "content": "block+" }],
								["paragraph", { "content": "inline*", "group": "block" }],
								["text", { "group": "inline" }]
							],
							"marks": [["em", {}], ["strong", {}]],
							"topNode": "doc"
						}
					}
				}
			}`)).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		data := obj.Value("data").Object()
		data.HasValue("type", "io.cozy.files")
		data.Value("id").String().NotEmpty()

		attrs := data.Value("attributes").Object()
		attrs.HasValue("type", "file")
		attrs.Value("name").String().Contains(".cozy-note")
		attrs.HasValue("mime", "text/vnd.cozy.note+markdown")
	})

	t.Run("OpenNoteFromSharedDrive", func(t *testing.T) {
		eA, eB, _ := env.createClients(t)

		// First create a note
		noteObj := eA.POST("/sharings/drives/"+env.firstSharingID+"/notes").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
				"data": {
					"type": "io.cozy.notes.documents",
					"attributes": {
						"title": "Note to Open",
						"dir_id": "` + env.meetingsDirID + `",
						"schema": {
							"nodes": [
								["doc", { "content": "block+" }],
								["paragraph", { "content": "inline*", "group": "block" }],
								["text", { "group": "inline" }]
							],
							"marks": [],
							"topNode": "doc"
						}
					}
				}
			}`)).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		noteID := noteObj.Value("data").Object().Value("id").String().Raw()

		// Open the note as Betty (who has write access, ReadOnly: false)
		obj := eB.GET("/sharings/drives/"+env.firstSharingID+"/notes/"+noteID+"/open").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		data := obj.Value("data").Object()
		data.HasValue("type", consts.NotesURL)
		data.HasValue("id", noteID)

		attrs := data.Value("attributes").Object()
		attrs.HasValue("note_id", noteID)
		sharecode := attrs.Value("sharecode").String().NotEmpty().Raw()

		permObj := eA.GET("/permissions/self").
			WithHeader("Authorization", "Bearer "+sharecode).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		// The permissions should include write verbs (POST, PUT, PATCH, DELETE), not just GET
		permAttrs := permObj.Value("data").Object().Value("attributes").Object()
		perms := permAttrs.Value("permissions").Object()
		for _, rule := range perms.Iter() {
			verbs := rule.Object().Value("verbs").Array()
			verbs.Length().Gt(1)
			break
		}
	})

	t.Run("OpenNoteWithUnknownIDFromSharedDrive", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		// The member token carries ALL verbs, so the guard is what rejects
		// the unknown target: effective-access resolution hits os.ErrNotExist
		// and must answer 404, not a wrapped internal error.
		eB.GET("/sharings/drives/"+env.firstSharingID+"/notes/unknown-note-id/open").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(http.StatusNotFound)
	})

	t.Run("OpenFileWithEditorFromSharedDrive", func(t *testing.T) {
		eA, eB, _ := env.createClients(t)

		fileID := createFileWithMime(t, eA, env.meetingsDirID, "drawing.excalidraw", env.acmeToken, "application/json")

		obj := eB.GET("/sharings/drives/"+env.firstSharingID+"/editor/"+fileID+"/open").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		data := obj.Value("data").Object()
		data.ValueEqual("type", consts.Files)
		data.ValueEqual("id", fileID)

		attrs := data.Value("attributes").Object()
		attrs.ValueEqual("file_id", fileID)
		attrs.Value("instance").String().NotEmpty()
		attrs.Value("sharecode").String().NotEmpty()
	})

	t.Run("OpenPDFWithOnlyOfficeFromSharedDrive", func(t *testing.T) {
		eA, eB, _ := env.createClients(t)
		config.GetConfig().Office = map[string]config.Office{
			config.DefaultInstanceContext: {
				OnlyOfficeURL: "https://documentserver.example",
				InboxSecret:   "inbox",
				OutboxSecret:  "outbox",
			},
		}
		pdfID := createFileWithMime(t, eA, env.meetingsDirID, "shared.pdf", env.acmeToken, "application/pdf")

		obj := eB.GET("/sharings/drives/"+env.firstSharingID+"/office/"+pdfID+"/open").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(http.StatusOK).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		attrs := obj.Path("$.data.attributes").Object()
		attrs.Value("instance").String().IsEqual(env.acme.Domain)
		oo := attrs.Value("onlyoffice").Object()
		oo.ValueEqual("documentType", "pdf")
		document := oo.Value("document").Object()
		document.ValueEqual("fileType", "pdf")
		document.NotContainsKey("filetype")
		document.Value("permissions").Object().ValueEqual("edit", true)
	})

	t.Run("CreateNoteWithoutAuth", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		eB.POST("/sharings/drives/"+env.firstSharingID+"/notes").
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
				"data": {
					"type": "io.cozy.notes.documents",
					"attributes": {
						"title": "Unauthorized",
						"dir_id": "` + env.meetingsDirID + `"
					}
				}
			}`)).
			Expect().Status(401)
	})
}

func TestSharedDriveRealtime(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)

	t.Run("ReceiveCreatedEvent", func(t *testing.T) {
		eA, eB, _ := env.createClients(t)

		ws := eB.GET("/sharings/drives/" + env.firstSharingID + "/realtime").
			WithWebsocketUpgrade().
			Expect().Status(http.StatusSwitchingProtocols).
			Websocket()
		defer ws.Disconnect()

		authDriveRealtime(t, ws, env.bettyToken)

		// Create a file as owner
		newFileID := createFile(t, eA, env.meetingsDirID, "RealtimeTest.txt", env.acmeToken)

		// Verify Betty receives the CREATED event
		obj := ws.Expect().TextMessage().JSON().Object()
		obj.HasValue("event", "CREATED")
		payload := obj.Value("payload").Object()
		payload.HasValue("type", consts.Files)
		payload.HasValue("id", newFileID)
	})

	t.Run("AnswerCloseInProxyMode", func(t *testing.T) {
		_, eB, _ := env.createClients(t)
		ws := eB.GET("/sharings/drives/" + env.firstSharingID + "/realtime").
			WithWebsocketUpgrade().
			Expect().Status(http.StatusSwitchingProtocols).
			Websocket()
		defer ws.Disconnect()

		// lets the proxy reach the owner, to check that it leaves it
		authDriveRealtime(t, ws, env.bettyToken)
		expectCloseAnswered(ws)
		// No realtime handler must outlive its client
		waitForGoroutine(t, "sharings.wsOwner", false, "the owner handler outlived its client")
	})

	t.Run("AnswerCloseInOwnerMode", func(t *testing.T) {
		eA, _, _ := env.createClients(t)
		s, err := sharing.FindSharing(env.betty, env.firstSharingID)
		require.NoError(t, err)
		ws := eA.GET("/sharings/drives/" + env.firstSharingID + "/realtime").
			WithWebsocketUpgrade().
			Expect().Status(http.StatusSwitchingProtocols).
			Websocket()
		defer ws.Disconnect()

		ws.WriteText(fmt.Sprintf(`{"method": "AUTH", "payload": "%s"}`, s.Credentials[0].DriveToken))
		expectCloseAnswered(ws)
	})

	t.Run("IgnoreUnrelatedEventForFileRootSharedDrive", func(t *testing.T) {
		eA, eB, _ := env.createClients(t)

		rootFileID := createFile(t, eA, "", "RealtimeRootIgnore.txt", env.acmeToken)
		sharingID, _ := createFileRootSharedDrive(
			t,
			env.acme,
			env.acmeToken,
			env.tsA.URL,
			rootFileID,
			"Realtime file-root shared drive",
			[]RecipientInfo{{Name: "Betty", Email: "betty@example.net", ReadOnly: false}},
		)
		acceptSharedDriveForBetty(t, env.acme, env.betty, env.tsA.URL, env.tsB.URL, sharingID)

		ws := eB.GET("/sharings/drives/" + sharingID + "/realtime").
			WithWebsocketUpgrade().
			Expect().Status(http.StatusSwitchingProtocols).
			Websocket()
		defer ws.Disconnect()

		authDriveRealtime(t, ws, env.bettyToken)

		unrelatedFileID := createFile(t, eA, "", "RealtimeOutside.txt", env.acmeToken)
		realtime.GetHub().Publish(env.acme, realtime.EventUpdate, &vfs.FileDoc{
			Type:    consts.Files,
			DocID:   unrelatedFileID,
			DocName: "RealtimeOutsideRenamed.txt",
		}, nil)

		raw := ws.Raw()
		require.NoError(t, raw.SetReadDeadline(time.Now().Add(250*time.Millisecond)))
		_, _, err := raw.ReadMessage()
		require.Error(t, err)
		netErr, ok := err.(net.Error)
		require.True(t, ok, "expected a timeout while waiting for an unrelated file event")
		require.True(t, netErr.Timeout(), "expected a timeout while waiting for an unrelated file event")
	})

	t.Run("ReceiveUpdatedEventForFileRootSharedDrive", func(t *testing.T) {
		eA, eB, _ := env.createClients(t)

		rootFileID := createFile(t, eA, "", "RealtimeRootUpdate.txt", env.acmeToken)
		sharingID, _ := createFileRootSharedDrive(
			t,
			env.acme,
			env.acmeToken,
			env.tsA.URL,
			rootFileID,
			"Realtime file-root shared drive",
			[]RecipientInfo{{Name: "Betty", Email: "betty@example.net", ReadOnly: false}},
		)
		acceptSharedDriveForBetty(t, env.acme, env.betty, env.tsA.URL, env.tsB.URL, sharingID)

		ws := eB.GET("/sharings/drives/" + sharingID + "/realtime").
			WithWebsocketUpgrade().
			Expect().Status(http.StatusSwitchingProtocols).
			Websocket()
		defer ws.Disconnect()

		authDriveRealtime(t, ws, env.bettyToken)

		raw := ws.Raw()
		require.NoError(t, raw.SetReadDeadline(time.Now().Add(5*time.Second)))

		realtime.GetHub().Publish(env.acme, realtime.EventUpdate, &vfs.FileDoc{
			Type:    consts.Files,
			DocID:   rootFileID,
			DocName: "RealtimeRootRenamed.txt",
		}, nil)

		var msg struct {
			Event   string `json:"event"`
			Payload struct {
				Type string `json:"type"`
				ID   string `json:"id"`
				Doc  struct {
					ID   string `json:"id"`
					Name string `json:"name"`
				} `json:"doc"`
			} `json:"payload"`
		}
		require.NoError(t, raw.ReadJSON(&msg))
		require.Equal(t, "UPDATED", msg.Event)
		require.Equal(t, consts.Files, msg.Payload.Type)
		require.Equal(t, rootFileID, msg.Payload.ID)
		require.Equal(t, "RealtimeRootRenamed.txt", msg.Payload.Doc.Name)
	})
}

// expectCloseAnswered sends a close frame and expects the stack to answer
// it: a browser keeps a socket half-open until then.
func expectCloseAnswered(ws *httpexpect.Websocket) {
	ws.Close().WithReadTimeout(5 * time.Second)
	for { // an event of an earlier subtest may come first
		msg := ws.Expect()
		if typ, _, _ := msg.Raw(); typ != websocket.TextMessage {
			msg.CloseMessage()
			return
		}
	}
}

// authDriveRealtime sends the AUTH of a drive realtime socket and waits for
// the stack to forward the events: it subscribes after the AUTH, in a goroutine.
func authDriveRealtime(t *testing.T, ws *httpexpect.Websocket, token string) {
	t.Helper()
	waitForGoroutine(t, "sharings.forwardEvents", false,
		"a drive realtime handler of an earlier test is still running")
	ws.WriteText(fmt.Sprintf(`{"method": "AUTH", "payload": %q}`, token))
	waitForGoroutine(t, "sharings.forwardEvents", true,
		"the stack has not subscribed to the events after the AUTH")
}

// waitForGoroutine waits until a goroutine runs funcName, or none does.
func waitForGoroutine(t *testing.T, funcName string, running bool, msg string) {
	t.Helper()
	require.Eventually(t, func() bool {
		var buf bytes.Buffer
		_ = pprof.Lookup("goroutine").WriteTo(&buf, 1)
		return strings.Contains(buf.String(), funcName) == running
	}, 5*time.Second, 10*time.Millisecond, msg)
}

// TestSharedDriveRealtimeHijack checks the same-stack shortcut of
// GET /sharings/drives/:id/realtime: it must be authorized by the owner's copy
// of the sharing, never by the recipient's one, which anybody can forge.
func TestSharedDriveRealtimeHijack(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	// The owner is found on the stack by its domain, which triggers the hijack mode
	ownerURL := "http://" + env.acme.Domain
	setBettyDoc := func(t *testing.T, token string) {
		s, err := sharing.FindSharing(env.betty, env.firstSharingID)
		require.NoError(t, err)
		s.Members[0].Instance = ownerURL
		if token != "" {
			s.Credentials[0].DriveToken = token
		}
		require.NoError(t, couchdb.UpdateDoc(env.betty, s))
	}

	t.Run("ReceiveEventsWithValidToken", func(t *testing.T) {
		setBettyDoc(t, "")
		eA, eB, _ := env.createClients(t)

		ws := eB.GET("/sharings/drives/" + env.firstSharingID + "/realtime").
			WithWebsocketUpgrade().
			Expect().Status(http.StatusSwitchingProtocols).
			Websocket()
		defer ws.Disconnect()

		authDriveRealtime(t, ws, env.bettyToken)

		newFileID := createFile(t, eA, env.meetingsDirID, "HijackRealtime.txt", env.acmeToken)
		obj := ws.Expect().TextMessage().JSON().Object()
		obj.HasValue("event", "CREATED")
		obj.Value("payload").Object().HasValue("id", newFileID)
	})

	t.Run("AnswerCloseInHijackMode", func(t *testing.T) {
		setBettyDoc(t, "")
		_, eB, _ := env.createClients(t)
		ws := eB.GET("/sharings/drives/" + env.firstSharingID + "/realtime").
			WithWebsocketUpgrade().
			Expect().Status(http.StatusSwitchingProtocols).
			Websocket()
		defer ws.Disconnect()

		ws.WriteText(fmt.Sprintf(`{"method": "AUTH", "payload": "%s"}`, env.bettyToken))
		expectCloseAnswered(ws)
	})

	t.Run("RejectDriveTokenUnknownToOwner", func(t *testing.T) {
		setBettyDoc(t, "forged-drive-token")
		_, eB, _ := env.createClients(t)

		eB.GET("/sharings/drives/" + env.firstSharingID + "/realtime").
			Expect().Status(http.StatusForbidden)
	})

	t.Run("RejectSharingDocPlantedByPut", func(t *testing.T) {
		_, eB, _ := env.createClients(t)
		forgedID := "forged" + crypto.GenerateRandomString(16)

		eB.PUT("/sharings/"+forgedID).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithJSON(map[string]any{"data": map[string]any{
				"id": forgedID, "type": consts.Sharings,
				"attributes": map[string]any{
					"description": "forged",
					"drive":       true,
					"rules":       []sharing.Rule{{Title: "t", DocType: consts.Files, Values: []string{env.checklistID}}},
					"members": []map[string]any{
						{"status": "owner", "instance": ownerURL},
						{"status": "pending", "email": "betty@example.net"},
					},
					"credentials": []map[string]any{{"drive_token": "forged-drive-token"}},
				},
			}}).
			Expect().Status(http.StatusCreated)

		eB.GET("/sharings/drives/" + forgedID + "/realtime").
			Expect().Status(http.StatusForbidden)
	})
}

// TestSharedDriveRealtimeNestedFolders checks the realtime delivery of
// GET /sharings/drives/:id/realtime when shared folders are nested
// (regression tests for issue #4845).
func TestSharedDriveRealtimeNestedFolders(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, _, _ := env.createClients(t)

	// Parent drive D1 shared with Dave; child drive D2 nested inside D1 and
	// shared with Betty only.
	driveName := "Realtime Parent Drive"
	d1ID, d1RootID, _ := createSharedDrive(t, DriveCreationMethodFromFolder,
		env.acme, env.acmeToken, env.tsA.URL, driveName, "d1",
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: false}})
	childDirID := createDirectory(t, eA, d1RootID, "Child", env.acmeToken)
	d2ID := createDriveOnFolder(t, eA, env.acme, childDirID, env.acmeToken,
		[]RecipientInfo{{Name: "Betty", Email: "betty@example.net", ReadOnly: false}})

	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, d1ID)
	acceptSharedDrive(t, env.acme, env.betty, "Betty", env.tsA.URL, env.tsB.URL, d2ID)

	t.Run("ParentSubscriberReceivesNestedChildContent", func(t *testing.T) {
		_, _, eD := env.createClients(t)

		ws := eD.GET("/sharings/drives/" + d1ID + "/realtime").
			WithWebsocketUpgrade().
			Expect().Status(http.StatusSwitchingProtocols).
			Websocket()
		defer ws.Disconnect()

		authDriveRealtime(t, ws, env.daveToken)

		nestedFileID := createFile(t, eA, childDirID, "InNestedChild.txt", env.acmeToken)

		obj := ws.Expect().TextMessage().JSON().Object()
		obj.HasValue("event", "CREATED")
		payload := obj.Value("payload").Object()
		payload.HasValue("type", consts.Files)
		payload.HasValue("id", nestedFileID)
	})

	t.Run("ChildSubscriberReceivesChildEvents", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		ws := eB.GET("/sharings/drives/" + d2ID + "/realtime").
			WithWebsocketUpgrade().
			Expect().Status(http.StatusSwitchingProtocols).
			Websocket()
		defer ws.Disconnect()

		authDriveRealtime(t, ws, env.bettyToken)

		childFileID := createFile(t, eA, childDirID, "ChildRealtime.txt", env.acmeToken)

		obj := ws.Expect().TextMessage().JSON().Object()
		obj.HasValue("event", "CREATED")
		payload := obj.Value("payload").Object()
		payload.HasValue("type", consts.Files)
		payload.HasValue("id", childFileID)
	})

	t.Run("ChildOnlyRecipientDoesNotReceiveParentSiblings", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		ws := eB.GET("/sharings/drives/" + d2ID + "/realtime").
			WithWebsocketUpgrade().
			Expect().Status(http.StatusSwitchingProtocols).
			Websocket()
		defer ws.Disconnect()

		authDriveRealtime(t, ws, env.bettyToken)

		// A sibling of the child folder, in the parent tree but outside it
		createFile(t, eA, d1RootID, "SiblingOutsideChild.txt", env.acmeToken)

		raw := ws.Raw()
		require.NoError(t, raw.SetReadDeadline(time.Now().Add(250*time.Millisecond)))
		_, _, err := raw.ReadMessage()
		require.Error(t, err)
		netErr, ok := err.(net.Error)
		require.True(t, ok, "expected a timeout while waiting for an event outside the child tree")
		require.True(t, netErr.Timeout(), "expected a timeout while waiting for an event outside the child tree")
	})

	t.Run("ParentSubscriberReceivesRenamedChildDir", func(t *testing.T) {
		_, _, eD := env.createClients(t)

		ws := eD.GET("/sharings/drives/" + d1ID + "/realtime").
			WithWebsocketUpgrade().
			Expect().Status(http.StatusSwitchingProtocols).
			Websocket()
		defer ws.Disconnect()

		authDriveRealtime(t, ws, env.daveToken)

		// The child shared folder itself is renamed: both the new and the
		// old paths are inside the parent tree
		realtime.GetHub().Publish(env.acme, realtime.EventUpdate, &vfs.DirDoc{
			Type:     consts.Files,
			DocID:    childDirID,
			DocName:  "ChildRenamed",
			Fullpath: "/" + driveName + "/ChildRenamed",
		}, &vfs.DirDoc{
			Type:     consts.Files,
			DocID:    childDirID,
			DocName:  "Child",
			Fullpath: "/" + driveName + "/Child",
		})

		obj := ws.Expect().TextMessage().JSON().Object()
		obj.HasValue("event", "UPDATED")
		payload := obj.Value("payload").Object()
		payload.HasValue("type", consts.Files)
		payload.HasValue("id", childDirID)
	})

	t.Run("ChildSubscriberReceivesTrashedFileEvent", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		ws := eB.GET("/sharings/drives/" + d2ID + "/realtime").
			WithWebsocketUpgrade().
			Expect().Status(http.StatusSwitchingProtocols).
			Websocket()
		defer ws.Disconnect()

		authDriveRealtime(t, ws, env.bettyToken)

		// A file inside the child folder is trashed: the event doc carries
		// Trashed=true and its RestorePath points inside the child tree
		realtime.GetHub().Publish(env.acme, realtime.EventUpdate, &vfs.FileDoc{
			Type:        consts.Files,
			DocID:       "trashed-child-file",
			DocName:     "Gone.txt",
			Trashed:     true,
			DirID:       childDirID,
			RestorePath: "/" + driveName + "/Child",
		}, nil)

		obj := ws.Expect().TextMessage().JSON().Object()
		obj.HasValue("event", "UPDATED")
		payload := obj.Value("payload").Object()
		payload.HasValue("type", consts.Files)
		payload.HasValue("id", "trashed-child-file")
	})
}

func TestSharedDriveRevocation(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)

	// Create a new shared drive specifically for revocation testing
	// so we don't affect other tests
	sharingID, rootDirID, _ := createSharedDrive(
		t,
		DriveCreationMethodLegacy,
		env.acme,
		env.acmeToken,
		env.tsA.URL,
		"Revocation Test Drive",
		"Drive for testing revocation",
		nil,
	)
	acceptSharedDriveForBetty(t, env.acme, env.betty, env.tsA.URL, env.tsB.URL, sharingID)

	// Create a test file in the drive
	eA, _, _ := env.createClients(t)
	fileID := createFile(t, eA, rootDirID, "RevocationTestFile.txt", env.acmeToken)

	t.Run("RecipientCanInitiallyAccess", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		eB.GET("/sharings/drives/"+sharingID+"/"+fileID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200)
	})

	t.Run("RemoveRecipient", func(t *testing.T) {
		eA, _, _ := env.createClients(t)

		eA.DELETE("/sharings/"+sharingID+"/recipients/1").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(204)
	})

	t.Run("RevokedRecipientCannotAccess", func(t *testing.T) {
		_, eB, _ := env.createClients(t)

		eB.GET("/sharings/drives/"+sharingID+"/"+fileID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(403)

		eB.GET("/sharings/drives/"+sharingID+"/metadata").
			WithQuery("Path", "/RevocationTestFile.txt").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(403)

		eB.GET("/sharings/drives/"+sharingID+"/_changes").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(403)
	})

	t.Run("RemoveRemainingRecipient", func(t *testing.T) {
		eA, _, _ := env.createClients(t)

		eA.DELETE("/sharings/"+sharingID+"/recipients/2").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(204)
	})

	t.Run("OwnerSharingIsDeleted", func(t *testing.T) {
		require.Eventually(t, func() bool {
			_, err := sharing.FindSharing(env.acme, sharingID)
			return couchdb.IsNotFoundError(err)
		}, 5*time.Second, 100*time.Millisecond, "Owner's drive sharing document should be deleted after the last recipient is revoked")
	})

	t.Run("OwnerRootReferenceIsRemoved", func(t *testing.T) {
		requireNoDirSharingReference(t, env.acme, rootDirID, sharingID)
	})

	t.Run("OwnerRootCanBeSharedAgain", func(t *testing.T) {
		eA, _, _ := env.createClients(t)

		eA.POST("/sharings/drives").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(fmt.Sprintf(`{
				"data": {
					"type": "%s",
					"attributes": {
						"description": "Recreated drive after recipient revocation",
						"folder_id": "%s"
					}
				}
			}`, consts.Sharings, rootDirID))).
			Expect().Status(http.StatusCreated)
	})

	t.Run("RevokeAllRecipientsDeletesOwnerSharing", func(t *testing.T) {
		allSharingID, allRootDirID, _ := createSharedDrive(
			t,
			DriveCreationMethodLegacy,
			env.acme,
			env.acmeToken,
			env.tsA.URL,
			"Revoke All Recipients Drive",
			"Drive for testing full revocation",
			[]RecipientInfo{{Name: "Betty", Email: "betty@example.net", ReadOnly: false}},
		)
		acceptSharedDriveForBetty(t, env.acme, env.betty, env.tsA.URL, env.tsB.URL, allSharingID)

		eA, _, _ := env.createClients(t)
		eA.DELETE("/sharings/"+allSharingID+"/recipients").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(204)

		require.Eventually(t, func() bool {
			_, err := sharing.FindSharing(env.acme, allSharingID)
			return couchdb.IsNotFoundError(err)
		}, 5*time.Second, 100*time.Millisecond, "Owner's drive sharing document should be deleted after revoking all recipients")

		requireNoDirSharingReference(t, env.acme, allRootDirID, allSharingID)
	})
}

func TestFileRootSharedDriveLastRecipientRemovalCleansReference(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDriveParticipants(t, nil)
	eA, _, _ := env.createClients(t)

	rootFileID := createFile(t, eA, "", "FileRootRevocationReference.txt", env.acmeToken)
	sharingID, _ := createFileRootSharedDrive(
		t,
		env.acme,
		env.acmeToken,
		env.tsA.URL,
		rootFileID,
		"File root drive for reference cleanup",
		[]RecipientInfo{{Name: "Betty", Email: "betty@example.net", ReadOnly: false}},
	)
	acceptSharedDriveForBetty(t, env.acme, env.betty, env.tsA.URL, env.tsB.URL, sharingID)

	eA.DELETE("/sharings/"+sharingID+"/recipients/1").
		WithHeader("Authorization", "Bearer "+env.acmeToken).
		Expect().Status(http.StatusNoContent)

	require.Eventually(t, func() bool {
		_, err := sharing.FindSharing(env.acme, sharingID)
		return couchdb.IsNotFoundError(err)
	}, 5*time.Second, 100*time.Millisecond, "Owner's file-root drive sharing document should be deleted after the last recipient is revoked")

	requireNoFileSharingReference(t, env.acme, rootFileID, sharingID)

	eA.POST("/sharings/drives").
		WithHeader("Authorization", "Bearer "+env.acmeToken).
		WithHeader("Content-Type", "application/vnd.api+json").
		WithBytes([]byte(fmt.Sprintf(`{
			"data": {
				"type": "%s",
				"attributes": {
					"description": "Recreated file root drive after recipient revocation",
					"file_id": "%s"
				}
			}
		}`, consts.Sharings, rootFileID))).
		Expect().Status(http.StatusCreated)
}

func TestOpeningPendingSharedDriveShortcutClearsNewsCounter(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, eB, _ := env.createClients(t)
	sharingID := createDirectRecipientDriveSharing(
		t,
		env.acme,
		eA,
		env.acmeToken,
		"Betty Pending",
		"betty@example.net",
		env.tsB.URL,
		"Pending Revocation Drive",
		"Pending drive for revocation counter",
	)

	recipientSharing := waitForSharingOnRecipient(t, env.betty, sharingID)
	require.NotEmpty(t, recipientSharing.ShortcutID)
	newShortcutID := recipientSharing.ShortcutID

	eB.GET("/sharings/news").
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		Expect().Status(http.StatusOK).
		JSON().Object().
		Path("$.meta.count").Number().IsEqual(1)

	loginSharingRecipient(t, eB)
	FakeOwnerInstanceForSharing(t, env.betty, env.tsA.URL, sharingID)
	require.NotEmpty(t, recipientSharing.Credentials)
	require.NotEmpty(t, recipientSharing.Credentials[0].State)
	authorizeLink := fmt.Sprintf(
		"%s/auth/authorize/sharing?sharing_id=%s&state=%s",
		env.tsB.URL,
		sharingID,
		url.QueryEscape(recipientSharing.Credentials[0].State),
	)
	openSharingAuthorize(t, eB, authorizeLink, sharingID)

	recipientSharing, err := sharing.FindSharing(env.betty, sharingID)
	require.NoError(t, err)
	require.NotEmpty(t, recipientSharing.ShortcutID)
	seenShortcutID := recipientSharing.ShortcutID
	require.Equal(t, newShortcutID, seenShortcutID)

	eB.GET("/sharings/news").
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		Expect().Status(http.StatusOK).
		JSON().Object().
		Path("$.meta.count").Number().IsEqual(0)

	require.Eventually(t, func() bool {
		count, err := sharing.CountNewShortcuts(env.betty)
		return err == nil && count == 0
	}, 5*time.Second, 100*time.Millisecond, "Betty's sharing counter should not include the opened pending drive")

	require.Eventually(t, func() bool {
		_, err := env.betty.VFS().FileByID(newShortcutID)
		return err == nil
	}, 5*time.Second, 100*time.Millisecond, "Betty's opened shared-drive shortcut should still exist before revocation")

	eA.DELETE("/sharings/"+sharingID+"/recipients/1").
		WithHeader("Authorization", "Bearer "+env.acmeToken).
		Expect().Status(http.StatusNoContent)

	require.Eventually(t, func() bool {
		_, err := env.betty.VFS().FileByID(newShortcutID)
		return os.IsNotExist(err)
	}, 5*time.Second, 100*time.Millisecond, "Betty's opened shared-drive shortcut should be removed after revocation")
}

func TestBackgroundRealtimeConnectionKeepsSharingNew(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, eB, _ := env.createClients(t)
	sharingID := createDirectRecipientDriveSharing(
		t,
		env.acme,
		eA,
		env.acmeToken,
		"Betty Background",
		"betty@example.net",
		env.tsB.URL,
		"Background Realtime Drive",
		"Drive watched by a background indexer",
	)

	recipientSharing := waitForSharingOnRecipient(t, env.betty, sharingID)
	require.NotEmpty(t, recipientSharing.ShortcutID)
	shortcutID := recipientSharing.ShortcutID

	loginSharingRecipient(t, eB)
	FakeOwnerInstanceForSharing(t, env.betty, env.tsA.URL, sharingID)
	require.NotEmpty(t, recipientSharing.Credentials)
	require.NotEmpty(t, recipientSharing.Credentials[0].State)
	authorizeLink := fmt.Sprintf(
		"%s/auth/authorize/sharing?sharing_id=%s&state=%s",
		env.tsB.URL,
		sharingID,
		url.QueryEscape(recipientSharing.Credentials[0].State),
	)
	openSharingAuthorize(t, eB, authorizeLink, sharingID)

	// Put the shortcut back in the "new" state, like after an auto-accepted
	// sharing where the user has not looked at the drive yet.
	setShortcutSharingStatus(t, env.betty, shortcutID, "new")

	ws := eB.GET("/sharings/drives/"+sharingID+"/realtime").
		WithQuery("background", "true").
		WithWebsocketUpgrade().
		Expect().Status(http.StatusSwitchingProtocols).
		Websocket()
	ws.WriteText(fmt.Sprintf(`{"method": "AUTH", "payload": "%s"}`, env.bettyToken))
	time.Sleep(300 * time.Millisecond)
	ws.Disconnect()

	count, err := sharing.CountNewShortcuts(env.betty)
	require.NoError(t, err)
	require.Equal(t, 1, count, "a background realtime connection should not mark the sharing as seen")

	ws = eB.GET("/sharings/drives/" + sharingID + "/realtime").
		WithWebsocketUpgrade().
		Expect().Status(http.StatusSwitchingProtocols).
		Websocket()
	defer ws.Disconnect()
	ws.WriteText(fmt.Sprintf(`{"method": "AUTH", "payload": "%s"}`, env.bettyToken))

	require.Eventually(t, func() bool {
		count, err := sharing.CountNewShortcuts(env.betty)
		return err == nil && count == 0
	}, 5*time.Second, 100*time.Millisecond, "a foreground realtime connection should mark the sharing as seen")
}

func setShortcutSharingStatus(t *testing.T, inst *instance.Instance, shortcutID, status string) {
	t.Helper()
	file, err := inst.VFS().FileByID(shortcutID)
	require.NoError(t, err)
	old := file.Clone().(*vfs.FileDoc)
	meta, ok := file.Metadata["sharing"].(map[string]interface{})
	require.True(t, ok, "shortcut should carry sharing metadata")
	meta["status"] = status
	require.NoError(t, inst.VFS().UpdateFileDoc(old, file))
}

func TestDirectoryRootSharedDriveOwnerDeletionRevokesRecipient(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, eB, _ := env.createClients(t)

	sharingID, rootDirID, _ := createSharedDrive(
		t,
		DriveCreationMethodFromFolder,
		env.acme,
		env.acmeToken,
		env.tsA.URL,
		"Deleted Root Drive",
		"Drive deleted by owner",
		nil,
	)

	eOwnerSharing := newSharingExpect(t, env.tsA.URL)
	eBettySharing := newSharingExpect(t, env.tsB.URL)
	loginSharingRecipient(t, eBettySharing)
	authorizeLink := prepareSharingAuthorizeLink(t, env.acme, "Betty", sharingID, eOwnerSharing, env.tsB.URL)
	FakeOwnerInstanceForSharing(t, env.betty, env.tsA.URL, sharingID)
	openSharingAuthorize(t, eBettySharing, authorizeLink, sharingID)
	waitForDriveSharingReadyOnOwner(t, eOwnerSharing, env.acmeToken, sharingID)
	waitForDriveSharingActiveOnRecipient(t, env.betty, sharingID)

	recipientSharing, err := sharing.FindSharing(env.betty, sharingID)
	require.NoError(t, err)
	require.NotEmpty(t, recipientSharing.ShortcutID)
	shortcutID := recipientSharing.ShortcutID
	_, err = env.betty.VFS().FileByID(shortcutID)
	require.NoError(t, err)

	sharedDriveVisibleForBetty := func() bool {
		obj := eB.GET("/sharings/drives").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(http.StatusOK).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		for _, item := range obj.Value("data").Array().Iter() {
			if item.Object().Value("id").String().Raw() == sharingID {
				return true
			}
		}
		return false
	}

	require.True(t, sharedDriveVisibleForBetty(), "Betty should initially see the accepted shared drive")

	eB.GET("/sharings/drives/"+sharingID+"/"+rootDirID).
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		Expect().Status(http.StatusOK)

	eA.DELETE("/files/"+rootDirID).
		WithHeader("Authorization", "Bearer "+env.acmeToken).
		Expect().Status(http.StatusOK)

	require.Eventually(t, func() bool {
		return !sharedDriveVisibleForBetty()
	}, 5*time.Second, 100*time.Millisecond, "Betty should no longer see a shared drive after its owner deletes the root folder")

	require.Eventually(t, func() bool {
		_, err := sharing.FindSharing(env.acme, sharingID)
		return couchdb.IsNotFoundError(err)
	}, 5*time.Second, 100*time.Millisecond, "Owner's sharing document should be deleted after deleting the shared-drive root folder")

	require.Eventually(t, func() bool {
		_, err := env.betty.VFS().FileByID(shortcutID)
		return os.IsNotExist(err)
	}, 5*time.Second, 100*time.Millisecond, "Betty's shared-drive shortcut should be removed after the owner deletes the root folder")
}

func TestFileRootSharedDriveOwnerDeletionRevokesRecipient(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDriveParticipants(t, nil)
	eA, eB, _ := env.createClients(t)

	rootFileID := createFile(t, eA, "", "Deleted Root File.txt", env.acmeToken)
	sharingID, _ := createFileRootSharedDrive(
		t,
		env.acme,
		env.acmeToken,
		env.tsA.URL,
		rootFileID,
		"File drive deleted by owner",
		[]RecipientInfo{{Name: "Betty", Email: "betty@example.net", ReadOnly: false}},
	)
	acceptSharedDriveForBetty(t, env.acme, env.betty, env.tsA.URL, env.tsB.URL, sharingID)
	waitForDriveSharingReadyOnOwner(t, eA, env.acmeToken, sharingID)
	waitForDriveSharingActiveOnRecipient(t, env.betty, sharingID)

	sharedDriveVisibleForBetty := func() bool {
		obj := eB.GET("/sharings/drives").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(http.StatusOK).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		for _, item := range obj.Value("data").Array().Iter() {
			if item.Object().Value("id").String().Raw() == sharingID {
				return true
			}
		}
		return false
	}

	require.True(t, sharedDriveVisibleForBetty(), "Betty should initially see the accepted file-root shared drive")

	eB.GET("/sharings/drives/"+sharingID+"/"+rootFileID).
		WithHeader("Authorization", "Bearer "+env.bettyToken).
		Expect().Status(http.StatusOK)

	eA.DELETE("/files/"+rootFileID).
		WithHeader("Authorization", "Bearer "+env.acmeToken).
		Expect().Status(http.StatusOK)

	require.Eventually(t, func() bool {
		return !sharedDriveVisibleForBetty()
	}, 5*time.Second, 100*time.Millisecond, "Betty should no longer see a file-root shared drive after its owner deletes the root file")

	require.Eventually(t, func() bool {
		_, err := sharing.FindSharing(env.acme, sharingID)
		return couchdb.IsNotFoundError(err)
	}, 5*time.Second, 100*time.Millisecond, "Owner's sharing document should be deleted after deleting the shared-drive root file")
}

// rootDirChildNames returns the names of the files and directories at the
// root of the instance VFS, i.e. what the user sees in "My Drive".
func rootDirChildNames(t *testing.T, inst *instance.Instance) []string {
	t.Helper()
	fs := inst.VFS()
	root, err := fs.DirByID(consts.RootDirID)
	require.NoError(t, err)

	var names []string
	iter := fs.DirIterator(root, nil)
	for {
		d, f, err := iter.Next()
		if err != nil {
			require.ErrorIs(t, err, vfs.ErrIteratorDone)
			return names
		}
		if f != nil {
			names = append(names, f.DocName)
		} else {
			names = append(names, d.DocName)
		}
	}
}

// TestSharedDriveRecipientSelfRevocation tests that a recipient can revoke themselves
// from a shared drive, the owner is properly notified, and nothing from the
// shared drive is left behind in the recipient's VFS.
func TestSharedDriveRecipientSelfRevocation(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, eB, _ := env.createClients(t)

	// Use the existing shared drive from setupSharedDrivesEnv where Betty is already a member
	sharingID := env.firstSharingID

	// The env accepts the drive through the authorize form, which doesn't
	// create the shortcut that Betty gets in "My Drive" when she accepts
	// from the link. Add it, so that the test matches what users have.
	recipientSharing, err := sharing.FindSharing(env.betty, sharingID)
	require.NoError(t, err)
	require.NoError(t, recipientSharing.AddShortcut(env.betty, ""))
	require.NotEmpty(t, recipientSharing.ShortcutID)
	shortcutID := recipientSharing.ShortcutID
	_, err = env.betty.VFS().FileByID(shortcutID)
	require.NoError(t, err, "Betty should have a shortcut to the shared drive before leaving it")

	t.Run("VerifyBettyIsMember", func(t *testing.T) {
		obj := eA.GET("/sharings/"+sharingID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()

		// Betty should be a ready member (member index 1, after owner)
		members := obj.Path("$.data.attributes.members").Array()
		members.Value(1).Object().HasValue("status", "ready")
		members.Value(1).Object().HasValue("name", "Betty")
	})

	t.Run("BettyRevokesHerself", func(t *testing.T) {
		// Betty revokes herself from the sharing
		eB.DELETE("/sharings/"+sharingID+"/recipients/self").
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(204)
	})

	t.Run("NothingIsLeftOnBettySide", func(t *testing.T) {
		_, err := env.betty.VFS().FileByID(shortcutID)
		require.True(t, os.IsNotExist(err), "Betty's shortcut to the shared drive should be removed, got %v", err)

		// The recipient never had a local copy of the drive, so leaving it
		// must not create one (it used to show up as "<name> (cancelled sharing)").
		_, err = env.betty.VFS().DirByID(env.firstRootDirID)
		require.True(t, os.IsNotExist(err), "no directory should be created for the shared drive root, got %v", err)

		for _, name := range rootDirChildNames(t, env.betty) {
			require.False(t, strings.HasPrefix(name, env.rootDirName),
				"Betty's root should not contain anything from the shared drive, found %q", name)
		}
	})

	t.Run("VerifyBettyIsRevokedOnOwnerSide", func(t *testing.T) {
		// Wait for the revocation notification to be processed on owner's side
		require.Eventually(t, func() bool {
			obj := eA.GET("/sharings/"+sharingID).
				WithHeader("Authorization", "Bearer "+env.acmeToken).
				Expect().Status(200).
				JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
				Object()

			status := obj.Path("$.data.attributes.members[1].status").String().Raw()
			return status == "revoked"
		}, 5*time.Second, 100*time.Millisecond, "Betty's status should be revoked on owner's side")
	})

	t.Run("OwnerCanAddBettyAgain", func(t *testing.T) {
		eA.GET("/files/"+env.firstRootDirID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(http.StatusOK)

		bettyContact, err := contact.FindByEmail(env.acme, "betty@example.net")
		require.NoError(t, err)

		eA.POST("/sharings/"+sharingID+"/recipients").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes(makeAddRecipientsPayload(t, sharingID, "recipients", bettyContact.ID())).
			Expect().Status(http.StatusOK)

		ownerSharing, err := sharing.FindSharing(env.acme, sharingID)
		require.NoError(t, err)

		bettyCount := 0
		for index, member := range ownerSharing.Members {
			if member.Email != "betty@example.net" {
				continue
			}
			bettyCount++
			require.Equal(t, 1, index)
			require.Equal(t, sharing.MemberStatusPendingInvitation, member.Status)
			require.False(t, member.ReadOnly)
		}
		require.Equal(t, 1, bettyCount)
		require.NotEmpty(t, ownerSharing.Credentials[0].State)
	})
}

// TestSharedDriveGroupDynamicMembership tests that when a contact is added to a group
// that is part of a shared drive, the new member automatically gets access to the drive
// without needing to accept a specific invitation.
func TestSharedDriveGroupDynamicMembership(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	build.BuildMode = build.ModeDev
	cfg := config.GetConfig()
	cfg.Assets = "../../assets"
	cfg.Contexts = map[string]interface{}{
		config.DefaultInstanceContext: map[string]interface{}{
			"sharing": map[string]interface{}{
				"auto_accept_trusted_contacts": true,
				"auto_accept_trusted":          true,
				"trusted_domains":              []interface{}{"cozy.local", "example.com", "127.0.0.1"},
			},
		},
	}
	_ = web.LoadSupportedLocales()
	testutils.NeedCouchdb(t)
	render, _ := statik.NewDirRenderer("../../assets")
	middlewares.BuildTemplates()
	require.NoError(t, dynamic.InitDynamicAssetFS(config.FsURL().String()))

	// Create owner instance (ACME)
	ownerSetup := testutils.NewSetup(t, t.Name()+"_owner")
	ownerInstance := ownerSetup.GetTestInstance(&lifecycle.Options{
		Email:      "owner@example.com",
		PublicName: "Owner",
	})
	ownerAppToken := generateAppToken(ownerInstance, "drive", consts.Files)
	tsOwner := ownerSetup.GetTestServerMultipleRoutes(map[string]func(*echo.Group){
		"/files":    files.Routes,
		"/sharings": sharings.Routes,
	})
	tsOwner.Config.Handler.(*echo.Echo).Renderer = render
	tsOwner.Config.Handler.(*echo.Echo).HTTPErrorHandler = errors.ErrorHandler
	t.Cleanup(tsOwner.Close)

	// Create first group member instance (Alice - already in the group when drive is created)
	aliceSetup := testutils.NewSetup(t, t.Name()+"_alice")
	aliceInstance := aliceSetup.GetTestInstance(&lifecycle.Options{
		Email:         "alice@example.com",
		PublicName:    "Alice",
		Passphrase:    "MyPassphrase",
		KdfIterations: 5000,
		Key:           "xxx",
	})
	aliceAppToken := generateAppToken(aliceInstance, "drive", consts.Files)
	tsAlice := aliceSetup.GetTestServerMultipleRoutes(map[string]func(*echo.Group){
		"/auth": func(g *echo.Group) {
			g.Use(middlewares.LoadSession)
			auth.Routes(g)
		},
		"/files":    files.Routes,
		"/sharings": sharings.Routes,
	})
	tsAlice.Config.Handler.(*echo.Echo).Renderer = render
	tsAlice.Config.Handler.(*echo.Echo).HTTPErrorHandler = errors.ErrorHandler
	t.Cleanup(tsAlice.Close)

	// Create new member instance (Bob - will be added to the group later)
	bobSetup := testutils.NewSetup(t, t.Name()+"_bob")
	bobInstance := bobSetup.GetTestInstance(&lifecycle.Options{
		Email:         "bob@example.com",
		PublicName:    "Bob",
		Passphrase:    "MyPassphrase",
		KdfIterations: 5000,
		Key:           "xxx",
	})
	bobAppToken := generateAppToken(bobInstance, "drive", consts.Files)
	tsBob := bobSetup.GetTestServerMultipleRoutes(map[string]func(*echo.Group){
		"/auth": func(g *echo.Group) {
			g.Use(middlewares.LoadSession)
			auth.Routes(g)
		},
		"/files":    files.Routes,
		"/sharings": sharings.Routes,
	})
	tsBob.Config.Handler.(*echo.Echo).Renderer = render
	tsBob.Config.Handler.(*echo.Echo).HTTPErrorHandler = errors.ErrorHandler
	t.Cleanup(tsBob.Close)

	eOwner := httpexpect.Default(t, tsOwner.URL)

	// Step 1: Create a group on owner's instance
	teamGroup := createGroupOnInstance(t, ownerInstance, "Team")

	// Step 2: Create Alice as a contact in that group on owner's instance (with Cozy URL for auto-accept)
	aliceContact := createContactInGroupWithCozy(t, ownerInstance, teamGroup, "Alice", "alice@example.com", tsAlice.URL)
	require.NotNil(t, aliceContact)
	// A late job would invite Alice a second time once the drive is shared.
	waitForShareGroupJobs(t, ownerInstance, aliceContact.ID())

	// Step 3: Create a directory for the shared drive
	sharedDirID := createRootDirectory(t, eOwner, "Team Drive", ownerAppToken)

	// Step 4: Create a file in the directory before sharing
	fileID := createFile(t, eOwner, sharedDirID, "TeamDocument.txt", ownerAppToken)

	// Step 5: Create a shared drive with the group as recipient
	obj := eOwner.POST("/sharings/drives").
		WithHeader("Authorization", "Bearer "+ownerAppToken).
		WithHeader("Content-Type", "application/vnd.api+json").
		WithBytes([]byte(`{
			"data": {
				"type": "` + consts.Sharings + `",
				"attributes": {
					"description": "Team Drive for dynamic membership test",
					"folder_id": "` + sharedDirID + `"
				},
				"relationships": {
					"recipients": {
						"data": [{"id": "` + teamGroup.ID() + `", "type": "` + consts.Groups + `"}]
					}
				}
			}
		}`)).
		Expect().Status(201).
		JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object()

	sharingID := obj.Value("data").Object().Value("id").String().NotEmpty().Raw()

	// Verify group and members are set correctly
	attrs := obj.Value("data").Object().Value("attributes").Object()
	groups := attrs.Value("groups").Array()
	groups.Length().IsEqual(1)
	groups.Value(0).Object().Value("id").IsEqual(teamGroup.ID())
	groups.Value(0).Object().Value("name").IsEqual("Team")

	members := attrs.Value("members").Array()
	members.Length().IsEqual(2) // Owner + Alice
	members.Value(1).Object().Value("name").IsEqual("Alice")
	members.Value(1).Object().Value("only_in_groups").IsEqual(true)
	members.Value(1).Object().Value("groups").Array().Value(0).IsEqual(0)

	// Step 6: Wait for the sharing to exist on Alice's instance, then set up the owner's URL
	eAlice := httpexpect.Default(t, tsAlice.URL)
	waitForSharingOnRecipientWithOwnerURL(t, aliceInstance, sharingID, tsOwner.URL)
	waitForAutoAcceptJobForSharing(t, aliceInstance, sharingID)

	// Step 7: Wait for Alice's sharing to be auto-accepted
	require.Eventually(t, func() bool {
		var s sharing.Sharing
		if err := couchdb.GetDoc(aliceInstance, consts.Sharings, sharingID, &s); err != nil {
			return false
		}
		return s.Active
	}, 10*time.Second, 500*time.Millisecond, "Alice's sharing should be auto-accepted and active")

	// Step 8: Verify Alice can access the file
	eAlice.GET("/sharings/drives/"+sharingID+"/"+fileID).
		WithHeader("Authorization", "Bearer "+aliceAppToken).
		Expect().Status(200)

	// Step 9: Create Bob as a contact WITHOUT the group initially (with Cozy URL for auto-accept)
	bobContact := createContactWithCozy(t, ownerInstance, "Bob", "bob@example.com", tsBob.URL)

	// Step 10: Add Bob to the group by updating the contact
	addContactToExistingGroup(t, ownerInstance, bobContact, teamGroup)

	// Step 11-12: the share-group trigger adds and invites Bob. Calling
	// UpdateGroups here too would invite him twice, and the second request
	// would reset the owner URL set on his side.
	var s sharing.Sharing
	require.Eventually(t, func() bool {
		s = sharing.Sharing{}
		err := couchdb.GetDoc(ownerInstance, consts.Sharings, sharingID, &s)
		return err == nil && len(s.Members) == 3 && s.Members[2].Status != sharing.MemberStatusMailNotSent
	}, 10*time.Second, 100*time.Millisecond, "Bob should be added to the sharing and invited")
	require.Equal(t, "Bob", s.Members[2].Name)
	require.True(t, s.Members[2].OnlyInGroups)
	require.Equal(t, []int{0}, s.Members[2].Groups)

	// Step 13: Wait for the sharing to exist on Bob's instance, then set up the owner's URL
	eBob := httpexpect.Default(t, tsBob.URL)
	waitForSharingOnRecipientWithOwnerURL(t, bobInstance, sharingID, tsOwner.URL)
	waitForAutoAcceptJobForSharing(t, bobInstance, sharingID)

	// Step 14: Verify Bob can access the shared drive after auto-accept
	// Wait for the sharing to be auto-accepted on Bob's side
	require.Eventually(t, func() bool {
		var s sharing.Sharing
		if err := couchdb.GetDoc(bobInstance, consts.Sharings, sharingID, &s); err != nil {
			return false
		}
		return s.Active
	}, 10*time.Second, 500*time.Millisecond, "Bob's sharing should be auto-accepted and active")

	// Step 15: Verify Bob can access the file in the shared drive
	eBob.GET("/sharings/drives/"+sharingID+"/"+fileID).
		WithHeader("Authorization", "Bearer "+bobAppToken).
		Expect().Status(200)

	// Step 16: Verify Bob can see the file content via download
	res := eBob.GET("/sharings/drives/"+sharingID+"/download/"+fileID).
		WithHeader("Authorization", "Bearer "+bobAppToken).
		Expect().Status(200)
	res.Body().IsEqual("foo")
}

// createGroupOnInstance creates a contact group on the specified instance.
func createGroupOnInstance(t *testing.T, inst *instance.Instance, name string) *contact.Group {
	t.Helper()
	g := contact.NewGroup()
	g.M["name"] = name
	require.NoError(t, couchdb.CreateDoc(inst, g))
	return g
}

// createContactInGroupWithCozy creates a contact in a group with a Cozy URL.
func createContactInGroupWithCozy(t *testing.T, inst *instance.Instance, g *contact.Group, name, email, cozyURL string) *contact.Contact {
	t.Helper()
	mail := map[string]interface{}{"address": email}
	c := contact.New()
	c.M["fullname"] = name
	c.M["email"] = []interface{}{mail}
	c.M["cozy"] = []interface{}{
		map[string]interface{}{"url": cozyURL, "primary": true},
	}
	c.M["relationships"] = map[string]interface{}{
		"groups": map[string]interface{}{
			"data": []interface{}{
				map[string]interface{}{
					"_id":   g.ID(),
					"_type": consts.Groups,
				},
			},
		},
	}
	require.NoError(t, couchdb.CreateDoc(inst, c))
	return c
}

// createContactWithCozy creates a contact with a Cozy URL but NOT in any group.
func createContactWithCozy(t *testing.T, inst *instance.Instance, name, email, cozyURL string) *contact.Contact {
	t.Helper()
	mail := map[string]interface{}{"address": email}
	c := contact.New()
	c.M["fullname"] = name
	c.M["email"] = []interface{}{mail}
	c.M["cozy"] = []interface{}{
		map[string]interface{}{"url": cozyURL, "primary": true},
	}
	require.NoError(t, couchdb.CreateDoc(inst, c))
	return c
}

// addContactToExistingGroup adds an existing contact to a group by updating the contact.
func addContactToExistingGroup(t *testing.T, inst *instance.Instance, c *contact.Contact, g *contact.Group) {
	t.Helper()

	// Get existing groups or create empty slice
	var existingGroups []interface{}
	if rels, ok := c.M["relationships"].(map[string]interface{}); ok {
		if groups, ok := rels["groups"].(map[string]interface{}); ok {
			if data, ok := groups["data"].([]interface{}); ok {
				existingGroups = data
			}
		}
	}

	// Add the new group
	existingGroups = append(existingGroups, map[string]interface{}{
		"_id":   g.ID(),
		"_type": consts.Groups,
	})

	// Update the contact
	c.M["relationships"] = map[string]interface{}{
		"groups": map[string]interface{}{
			"data": existingGroups,
		},
	}
	require.NoError(t, couchdb.UpdateDoc(inst, c))
}

// createDriveOnFolder creates a shared drive on an existing folder (e.g. a
// folder nested inside another shared drive) and returns the sharing ID.
func createDriveOnFolder(
	t *testing.T,
	e *httpexpect.Expect,
	inst *instance.Instance,
	folderID, token string,
	recipients []RecipientInfo,
) string {
	t.Helper()

	var rwRefs, roRefs []map[string]interface{}
	for _, r := range recipients {
		c := createContact(t, inst, r.Name, r.Email)
		ref := map[string]interface{}{"id": c.ID(), "type": consts.Contacts}
		if r.ReadOnly {
			roRefs = append(roRefs, ref)
		} else {
			rwRefs = append(rwRefs, ref)
		}
	}

	obj := e.POST("/sharings/drives").
		WithHeader("Authorization", "Bearer "+token).
		WithHeader("Content-Type", jsonAPIContentType).
		WithBytes(mustJSON(t, map[string]interface{}{
			"data": map[string]interface{}{
				"type": consts.Sharings,
				"attributes": map[string]interface{}{
					"description": "nested drive",
					"folder_id":   folderID,
				},
				"relationships": map[string]interface{}{
					"recipients":           map[string]interface{}{"data": rwRefs},
					"read_only_recipients": map[string]interface{}{"data": roRefs},
				},
			},
		})).
		Expect().Status(201).
		JSON(httpexpect.ContentOpts{MediaType: jsonAPIContentType}).
		Object()

	return obj.Value("data").Object().Value("id").String().NotEmpty().Raw()
}

func TestSharedDriveEffectiveAccessOnTargetedRoutes(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, _, eD := env.createClients(t)

	// D1: Dave is a read-only member of the whole drive.
	d1ID, d1RootID, _ := createSharedDrive(t, DriveCreationMethodFromFolder,
		env.acme, env.acmeToken, env.tsA.URL, "Effective Access D1", "d1",
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: true}})

	writableDirID := createDirectory(t, eA, d1RootID, "Writable", env.acmeToken)
	nestedFileID := createFile(t, eA, writableDirID, "nested.txt", env.acmeToken)
	outsideFileID := createFile(t, eA, d1RootID, "outside.txt", env.acmeToken)

	// D2: nested drive on the Writable folder, Dave has write access there.
	d2ID := createDriveOnFolder(t, eA, env.acme, writableDirID, env.acmeToken,
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: false}})

	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, d1ID)
	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, d2ID)

	renamePayload := func(id, name string) string {
		return `{"data":{"type":"io.cozy.files","id":"` + id + `","attributes":{"name":"` + name + `"}}}`
	}

	t.Run("ReadAllowedViaRootScope", func(t *testing.T) {
		eD.GET("/sharings/drives/"+d1ID+"/"+outsideFileID).
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(200)
	})

	t.Run("WriteDeniedWithReadOnlyRootScopeOnly", func(t *testing.T) {
		eD.PATCH("/sharings/drives/"+d1ID+"/"+outsideFileID).
			WithHeader("Authorization", "Bearer "+env.daveToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(renamePayload(outsideFileID, "renamed.txt"))).
			Expect().Status(403)
	})

	t.Run("WriteAllowedViaNestedScope", func(t *testing.T) {
		eD.PATCH("/sharings/drives/"+d1ID+"/"+nestedFileID).
			WithHeader("Authorization", "Bearer "+env.daveToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(renamePayload(nestedFileID, "renamed-nested.txt"))).
			Expect().Status(200)
	})

	t.Run("CopyToWritableDestination", func(t *testing.T) {
		eD.POST("/sharings/drives/"+d1ID+"/"+outsideFileID+"/copy").
			WithQuery("DirID", writableDirID).
			WithHeader("Authorization", "Bearer "+env.daveToken).
			WithBytes([]byte("")).
			Expect().Status(201)
	})

	t.Run("CopyToReadOnlyDestinationDenied", func(t *testing.T) {
		eD.POST("/sharings/drives/"+d1ID+"/"+nestedFileID+"/copy").
			WithQuery("DirID", d1RootID).
			WithHeader("Authorization", "Bearer "+env.daveToken).
			WithBytes([]byte("")).
			Expect().Status(403)
	})
}

func TestSharedDriveEffectiveAccessOnRootWriteRoutes(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, _, eD := env.createClients(t)

	// D1: Dave has write access on the whole drive.
	d1ID, d1RootID, _ := createSharedDrive(t, DriveCreationMethodFromFolder,
		env.acme, env.acmeToken, env.tsA.URL, "Root Write D1", "d1",
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: false}})

	subDirID := createDirectory(t, eA, d1RootID, "Sub", env.acmeToken)

	// D2: nested drive on Sub, Dave is read-only there, but keeps write
	// access on its root through the ancestor D1 scope.
	d2ID := createDriveOnFolder(t, eA, env.acme, subDirID, env.acmeToken,
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: true}})

	// D3: independent drive where Dave is read-only everywhere.
	d3ID, d3RootID, _ := createSharedDrive(t, DriveCreationMethodFromFolder,
		env.acme, env.acmeToken, env.tsA.URL, "Root Write D3", "d3",
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: true}})

	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, d1ID)
	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, d2ID)
	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, d3ID)

	notePayload := func(dirID string) string {
		return `{"data":{"type":"io.cozy.notes.documents","attributes":{"title":"N","dir_id":"` + dirID + `","schema":{"nodes":[["doc",{"content":"block+"}],["paragraph",{"content":"inline*","group":"block"}],["text",{"group":"inline"}]],"marks":[],"topNode":"doc"}}}}`
	}

	t.Run("RootWriteAllowedViaAncestorScope", func(t *testing.T) {
		eD.POST("/sharings/drives/"+d2ID+"/notes").
			WithHeader("Authorization", "Bearer "+env.daveToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(notePayload(subDirID))).
			Expect().Status(201)
	})

	t.Run("RootWriteDeniedForReadOnlyMember", func(t *testing.T) {
		eD.POST("/sharings/drives/"+d3ID+"/notes").
			WithHeader("Authorization", "Bearer "+env.daveToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(notePayload(d3RootID))).
			Expect().Status(403)
	})
}

func TestSharedDriveEffectiveAccessOnMoveDestination(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, _, eD := env.createClients(t)

	// D1: Dave is a read-only member of the whole drive.
	d1ID, d1RootID, _ := createSharedDrive(t, DriveCreationMethodFromFolder,
		env.acme, env.acmeToken, env.tsA.URL, "Move Dest D1", "d1",
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: true}})

	writableDirID := createDirectory(t, eA, d1RootID, "Writable", env.acmeToken)
	subDirID := createDirectory(t, eA, writableDirID, "Sub", env.acmeToken)
	nestedFileID := createFile(t, eA, writableDirID, "nested.txt", env.acmeToken)

	// D2: nested drive on the Writable folder, Dave has write access there.
	d2ID := createDriveOnFolder(t, eA, env.acme, writableDirID, env.acmeToken,
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: false}})

	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, d1ID)
	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, d2ID)

	movePayload := func(id, destID string) string {
		return `{"data":{"type":"io.cozy.files","id":"` + id + `",` +
			`"relationships":{"parent":{"data":{"type":"io.cozy.files","id":"` + destID + `"}}}}}`
	}

	t.Run("MoveToReadOnlyDestinationDenied", func(t *testing.T) {
		eD.PATCH("/sharings/drives/"+d1ID+"/"+nestedFileID).
			WithHeader("Authorization", "Bearer "+env.daveToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(movePayload(nestedFileID, d1RootID))).
			Expect().Status(403)
	})

	t.Run("MoveToWritableDestinationAllowed", func(t *testing.T) {
		eD.PATCH("/sharings/drives/"+d1ID+"/"+nestedFileID).
			WithHeader("Authorization", "Bearer "+env.daveToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(movePayload(nestedFileID, subDirID))).
			Expect().Status(200)
	})

	t.Run("RenameWithoutMoveAllowed", func(t *testing.T) {
		eD.PATCH("/sharings/drives/"+d1ID+"/"+nestedFileID).
			WithHeader("Authorization", "Bearer "+env.daveToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{"data":{"type":"io.cozy.files","id":"` + nestedFileID + `","attributes":{"name":"renamed.txt"}}}`)).
			Expect().Status(200)
	})
}

func TestFilesPatchRejectsSharedDriveMoves(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, _, _ := env.createClients(t)

	d1ID, d1RootID, _ := createSharedDrive(t, DriveCreationMethodFromFolder,
		env.acme, env.acmeToken, env.tsA.URL, "Patch Move D1", "d1",
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: false}})

	insideFileID := createFile(t, eA, d1RootID, "inside.txt", env.acmeToken)
	insideSubDirID := createDirectory(t, eA, d1RootID, "Sub", env.acmeToken)
	outsideDirID := createRootDirectory(t, eA, "OutsideDrive", env.acmeToken)
	outsideFileID := createFile(t, eA, outsideDirID, "outside.txt", env.acmeToken)
	otherOutsideDirID := createRootDirectory(t, eA, "OtherOutside", env.acmeToken)

	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, d1ID)

	movePayload := func(id, destID string) string {
		return `{"data":{"type":"io.cozy.files","id":"` + id + `",` +
			`"relationships":{"parent":{"data":{"type":"io.cozy.files","id":"` + destID + `"}}}}}`
	}

	t.Run("MoveFileInsideDriveAllowed", func(t *testing.T) {
		eA.PATCH("/files/"+insideFileID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(movePayload(insideFileID, insideSubDirID))).
			Expect().Status(200)
	})

	t.Run("BatchMoveDriveFileToOutsideDenied", func(t *testing.T) {
		// Batch PATCH aborts on the shared-drive rejection: the top-level
		// error handler renders it as a single 422 error, not a 500.
		batch := `{"data":[{"type":"io.cozy.files","id":"` + insideFileID + `",` +
			`"attributes":{},` +
			`"relationships":{"parent":{"data":{"type":"io.cozy.files","id":"` + outsideDirID + `"}}}}]}`
		eA.PATCH("/files/").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(batch)).
			Expect().Status(422).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).Object().
			Value("errors").Array().Value(0).Object().
			Value("status").IsEqual("422")
	})

	t.Run("MoveDriveFileToOutsideDenied", func(t *testing.T) {
		eA.PATCH("/files/"+insideFileID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(movePayload(insideFileID, outsideDirID))).
			Expect().Status(422)
	})

	t.Run("MoveOutsideFileIntoDriveDenied", func(t *testing.T) {
		eA.PATCH("/files/"+outsideFileID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(movePayload(outsideFileID, d1RootID))).
			Expect().Status(422)
	})

	t.Run("MoveOutsideDriveAllowed", func(t *testing.T) {
		eA.PATCH("/files/"+outsideFileID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(movePayload(outsideFileID, otherOutsideDirID))).
			Expect().Status(200)
	})

	t.Run("MoveIntoClassicSharingAllowed", func(t *testing.T) {
		// Only shared drives require POST /sharings/drives/move: moving into
		// a folder shared via a classic (non-drive) sharing stays allowed.
		classicDirID := createRootDirectory(t, eA, "ClassicShare", env.acmeToken)
		createClassicDirSharing(t, env.acme, classicDirID)
		eA.PATCH("/files/"+outsideFileID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(movePayload(outsideFileID, classicDirID))).
			Expect().Status(200)
	})
}

// createClassicDirSharing creates an active, owner-side classic (non-drive)
// sharing rooted at the given directory, stamping referenced_by on it.
func createClassicDirSharing(t *testing.T, inst *instance.Instance, rootID string) *sharing.Sharing {
	t.Helper()
	name, err := inst.SettingsPublicName()
	require.NoError(t, err)
	email, err := inst.SettingsEMail()
	require.NoError(t, err)
	s := &sharing.Sharing{
		Active: true,
		Owner:  true,
		Members: []sharing.Member{{
			Status:   sharing.MemberStatusOwner,
			Name:     name,
			Email:    email,
			Instance: "https://" + inst.Domain,
		}},
		Rules: []sharing.Rule{{
			Title:   "classic",
			DocType: consts.Files,
			Values:  []string{rootID},
		}},
	}
	require.NoError(t, couchdb.CreateDoc(inst, s))
	require.NoError(t, s.AddReferenceForSharing(inst, &s.Rules[0]))
	return s
}

func TestSharedDriveEffectiveAccessOnTrashRoutes(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, _, eD := env.createClients(t)

	// D1: Dave is a read-only member of the whole drive.
	d1ID, d1RootID, _ := createSharedDrive(t, DriveCreationMethodFromFolder,
		env.acme, env.acmeToken, env.tsA.URL, "Trash D1", "d1",
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: true}})

	writableDirID := createDirectory(t, eA, d1RootID, "Writable", env.acmeToken)
	nestedFileID := createFile(t, eA, writableDirID, "nested.txt", env.acmeToken)
	outsideFileID := createFile(t, eA, d1RootID, "outside.txt", env.acmeToken)

	// D2: nested drive on the Writable folder, Dave has write access there.
	d2ID := createDriveOnFolder(t, eA, env.acme, writableDirID, env.acmeToken,
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: false}})

	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, d1ID)
	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, d2ID)

	// The owner trashes one file from each location.
	eA.DELETE("/files/"+nestedFileID).
		WithHeader("Authorization", "Bearer "+env.acmeToken).
		Expect().Status(200)
	eA.DELETE("/files/"+outsideFileID).
		WithHeader("Authorization", "Bearer "+env.acmeToken).
		Expect().Status(200)

	t.Run("RestoreFromWritableFolderAllowed", func(t *testing.T) {
		eD.POST("/sharings/drives/"+d1ID+"/trash/"+nestedFileID).
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(200)
	})

	t.Run("RestoreFromReadOnlyFolderDenied", func(t *testing.T) {
		eD.POST("/sharings/drives/"+d1ID+"/trash/"+outsideFileID).
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(403)
	})

	t.Run("DestroyFromReadOnlyFolderDenied", func(t *testing.T) {
		eD.DELETE("/sharings/drives/"+d1ID+"/trash/"+outsideFileID).
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(403)
	})

	t.Run("RestoreOrDestroyFromAnotherSharingDenied", func(t *testing.T) {
		// Dave is found in another sharing by his email, which is not
		// verified, but the token of D1 gives no access to it.
		otherRootID := createRootDirectory(t, eA, "Other sharing with trash", env.acmeToken)
		otherFileID := createFile(t, eA, otherRootID, "other.txt", env.acmeToken)
		other := createTestSharing(t, env.acme, otherRootID, true)
		other.Members[1].Email = "dave@example.net"
		require.NoError(t, couchdb.UpdateDoc(env.acme, other))
		eA.DELETE("/files/"+otherFileID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(200)

		eD.POST("/sharings/drives/"+d1ID+"/trash/"+otherFileID).
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(403)
		eD.DELETE("/sharings/drives/"+d1ID+"/trash/"+otherFileID).
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(403)
		eA.GET("/files/"+otherFileID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: jsonAPIContentType}).
			Object().Path("$.data.attributes.trashed").Boolean().IsTrue()
	})
}

func TestSharedDrivePermanentDeleteViaPatch(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, _, eD := env.createClients(t)

	// D1: Dave is a read-only member of the whole drive.
	d1ID, d1RootID, _ := createSharedDrive(t, DriveCreationMethodFromFolder,
		env.acme, env.acmeToken, env.tsA.URL, "PermanentDelete D1", "d1",
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: true}})
	roFileID := createFile(t, eA, d1RootID, "readonly.txt", env.acmeToken)
	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, d1ID)

	// D2: Dave has write access.
	d2ID, d2RootID, _ := createSharedDrive(t, DriveCreationMethodFromFolder,
		env.acme, env.acmeToken, env.tsA.URL, "PermanentDelete D2", "d2",
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: false}})
	rwFileID := createFile(t, eA, d2RootID, "writable.txt", env.acmeToken)
	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, d2ID)

	permanentDeleteBody := func(fileID string) []byte {
		return []byte(`{
			"data": {
				"type": "io.cozy.files",
				"id": "` + fileID + `",
				"attributes": { "permanent_delete": true }
			}
		}`)
	}

	t.Run("ReadOnlyMemberDenied", func(t *testing.T) {
		eD.PATCH("/sharings/drives/"+d1ID+"/"+roFileID).
			WithHeader("Authorization", "Bearer "+env.daveToken).
			WithHeader("Content-Type", "application/json").
			WithBytes(permanentDeleteBody(roFileID)).
			Expect().Status(403)

		eA.GET("/files/"+roFileID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(200)
	})

	t.Run("ReadWriteMemberAllowed", func(t *testing.T) {
		eD.PATCH("/sharings/drives/"+d2ID+"/"+rwFileID).
			WithHeader("Authorization", "Bearer "+env.daveToken).
			WithHeader("Content-Type", "application/json").
			WithBytes(permanentDeleteBody(rwFileID)).
			Expect().Status(200)

		eA.GET("/files/"+rwFileID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(404)
	})

	t.Run("ReadWriteMemberRootDenied", func(t *testing.T) {
		eD.PATCH("/sharings/drives/"+d2ID+"/"+d2RootID).
			WithHeader("Authorization", "Bearer "+env.daveToken).
			WithHeader("Content-Type", "application/json").
			WithBytes(permanentDeleteBody(d2RootID)).
			Expect().Status(403)

		eA.GET("/files/"+d2RootID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(200)
	})

	// The owner can destroy the root: the destroy-time hook revokes and
	// deletes the drive sharing.
	t.Run("OwnerRootAllowedRevokesSharing", func(t *testing.T) {
		d3ID, d3RootID, _ := createSharedDrive(t, DriveCreationMethodFromFolder,
			env.acme, env.acmeToken, env.tsA.URL, "PermanentDelete D3", "d3", nil)

		eA.PATCH("/sharings/drives/"+d3ID+"/"+d3RootID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/json").
			WithBytes(permanentDeleteBody(d3RootID)).
			Expect().Status(200)

		eA.GET("/sharings/"+d3ID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(404)
	})
}

func TestSharedDriveRootProtection(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, _, eD := env.createClients(t)

	// D1: Dave is a read-write member: trashing or destroying the root of the
	// drive is owner-only, whatever the member's write access.
	d1ID, d1RootID, _ := createSharedDrive(t, DriveCreationMethodFromFolder,
		env.acme, env.acmeToken, env.tsA.URL, "RootProtection D1", "d1",
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: false}})
	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, d1ID)

	t.Run("MemberTrashRootDenied", func(t *testing.T) {
		eD.DELETE("/sharings/drives/"+d1ID+"/"+d1RootID).
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(403)

		eA.GET("/files/"+d1RootID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(200)
	})

	t.Run("MemberDestroyRootDenied", func(t *testing.T) {
		eD.DELETE("/sharings/drives/"+d1ID+"/trash/"+d1RootID).
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(403)
	})

	// The owner can trash the root: the trash hook revokes and deletes the
	// drive sharing.
	t.Run("OwnerTrashRootRevokesSharing", func(t *testing.T) {
		d2ID, d2RootID, _ := createSharedDrive(t, DriveCreationMethodFromFolder,
			env.acme, env.acmeToken, env.tsA.URL, "RootProtection D2", "d2", nil)

		eA.DELETE("/sharings/drives/"+d2ID+"/"+d2RootID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(200)

		eA.GET("/sharings/"+d2ID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(404)
	})
}

func TestSharedDriveEffectiveAccessOnMetadataByPath(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, _, eD := env.createClients(t)

	d1ID, d1RootID, _ := createSharedDrive(t, DriveCreationMethodFromFolder,
		env.acme, env.acmeToken, env.tsA.URL, "Metadata D1", "d1",
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: true}})

	createFile(t, eA, d1RootID, "inside.txt", env.acmeToken)
	outsideDirID := createRootDirectory(t, eA, "OutsideDrive", env.acmeToken)
	createFile(t, eA, outsideDirID, "outside.txt", env.acmeToken)

	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, d1ID)

	t.Run("PathInsideDriveAllowed", func(t *testing.T) {
		eD.GET("/sharings/drives/"+d1ID+"/metadata").
			WithQuery("Path", "/Metadata D1/inside.txt").
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(200)
	})

	t.Run("PathOutsideDriveNotFound", func(t *testing.T) {
		eD.GET("/sharings/drives/"+d1ID+"/metadata").
			WithQuery("Path", "/OutsideDrive/outside.txt").
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(404)
	})
}

func TestSharedDriveDownloadLinksEffectiveAccess(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, _, eD := env.createClients(t)

	// D1: Dave is a read-only member of the whole drive.
	d1ID, d1RootID, _ := createSharedDrive(t, DriveCreationMethodFromFolder,
		env.acme, env.acmeToken, env.tsA.URL, "Downloads D1", "d1",
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: true}})

	inScopeFileID := createFile(t, eA, d1RootID, "inside.txt", env.acmeToken)

	// A file outside every drive: Dave has no effective access to it.
	outsideDirID := createRootDirectory(t, eA, "OutsideDrive", env.acmeToken)
	outsideFileID := createFile(t, eA, outsideDirID, "outside.txt", env.acmeToken)

	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, d1ID)

	t.Run("DownloadInScopeAllowed", func(t *testing.T) {
		eD.POST("/sharings/drives/"+d1ID+"/downloads").
			WithQuery("Id", inScopeFileID).
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(200)
	})

	t.Run("DownloadOutOfScopeNotFound", func(t *testing.T) {
		eD.POST("/sharings/drives/"+d1ID+"/downloads").
			WithQuery("Id", outsideFileID).
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(404)
	})

	t.Run("ArchiveInScopeAllowed", func(t *testing.T) {
		eD.POST("/sharings/drives/"+d1ID+"/archive").
			WithHeader("Authorization", "Bearer "+env.daveToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(`{"data":{"type":"io.cozy.archives","attributes":{"ids":["` + inScopeFileID + `"]}}}`)).
			Expect().Status(200)
	})

	t.Run("ArchiveWithOutOfScopeNotFound", func(t *testing.T) {
		eD.POST("/sharings/drives/"+d1ID+"/archive").
			WithHeader("Authorization", "Bearer "+env.daveToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(`{"data":{"type":"io.cozy.archives","attributes":{"ids":["` + inScopeFileID + `","` + outsideFileID + `"]}}}`)).
			Expect().Status(404)
	})

	t.Run("ArchiveByPathInScopeAllowed", func(t *testing.T) {
		eD.POST("/sharings/drives/"+d1ID+"/archive").
			WithHeader("Authorization", "Bearer "+env.daveToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(`{"data":{"type":"io.cozy.archives","attributes":{"files":["/Downloads D1/inside.txt"]}}}`)).
			Expect().Status(200)
	})

	t.Run("ArchiveByPathOutOfScopeNotFound", func(t *testing.T) {
		eD.POST("/sharings/drives/"+d1ID+"/archive").
			WithHeader("Authorization", "Bearer "+env.daveToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(`{"data":{"type":"io.cozy.archives","attributes":{"files":["/OutsideDrive/outside.txt"]}}}`)).
			Expect().Status(404)
	})

	t.Run("ArchiveByFolderPathAllowed", func(t *testing.T) {
		eD.POST("/sharings/drives/"+d1ID+"/archive").
			WithHeader("Authorization", "Bearer "+env.daveToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(`{"data":{"type":"io.cozy.archives","attributes":{"files":["/Downloads D1"]}}}`)).
			Expect().Status(200)
	})

	t.Run("DownloadIdAndPathPrefersPath", func(t *testing.T) {
		eD.POST("/sharings/drives/"+d1ID+"/downloads").
			WithQuery("Id", inScopeFileID).
			WithQuery("Path", "/OutsideDrive/outside.txt").
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(404)

		eD.POST("/sharings/drives/"+d1ID+"/downloads").
			WithQuery("Id", outsideFileID).
			WithQuery("Path", "/Downloads D1/inside.txt").
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(200)
	})

	t.Run("ArchiveWithPageOutOfScopeNotFound", func(t *testing.T) {
		eD.POST("/sharings/drives/"+d1ID+"/archive").
			WithHeader("Authorization", "Bearer "+env.daveToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(`{"data":{"type":"io.cozy.archives","attributes":{"pages":[{"id":"` + outsideFileID + `","page":1}]}}}`)).
			Expect().Status(404)
	})

	t.Run("ArchiveWithPageInScopeAllowed", func(t *testing.T) {
		eD.POST("/sharings/drives/"+d1ID+"/archive").
			WithHeader("Authorization", "Bearer "+env.daveToken).
			WithHeader("Content-Type", "application/vnd.api+json").
			WithBytes([]byte(`{"data":{"type":"io.cozy.archives","attributes":{"pages":[{"id":"` + inScopeFileID + `","page":1}]}}}`)).
			Expect().Status(200)
	})

	t.Run("OwnerTokenUnrestricted", func(t *testing.T) {
		eA.POST("/sharings/drives/"+d1ID+"/downloads").
			WithQuery("Id", outsideFileID).
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(200)
	})
}

func TestSharedDriveOpenRoutesEffectiveAccess(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, _, eD := env.createClients(t)

	// D1: Dave is a read-only member of the whole drive.
	d1ID, d1RootID, _ := createSharedDrive(t, DriveCreationMethodFromFolder,
		env.acme, env.acmeToken, env.tsA.URL, "Open D1", "d1",
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: true}})

	// A note inside the drive, created by the owner.
	noteObj := eA.POST("/sharings/drives/"+d1ID+"/notes").
		WithHeader("Authorization", "Bearer "+env.acmeToken).
		WithHeader("Content-Type", "application/json").
		WithBytes([]byte(`{
			"data": {
				"type": "io.cozy.notes.documents",
				"attributes": {
					"title": "Drive Note",
					"dir_id": "` + d1RootID + `",
					"schema": {
						"nodes": [
							["doc", { "content": "block+" }],
							["paragraph", { "content": "inline*", "group": "block" }],
							["text", { "group": "inline" }]
						],
						"marks": [],
						"topNode": "doc"
					}
				}
			}
		}`)).
		Expect().Status(201).
		JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object()
	noteID := noteObj.Value("data").Object().Value("id").String().Raw()

	// A file outside every drive: Dave has no effective access to it.
	outsideDirID := createRootDirectory(t, eA, "OutsideOpen", env.acmeToken)
	outsideFileID := createFile(t, eA, outsideDirID, "outside.txt", env.acmeToken)

	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, d1ID)

	t.Run("OpenNoteInScopeAllowed", func(t *testing.T) {
		obj := eD.GET("/sharings/drives/"+d1ID+"/notes/"+noteID+"/open").
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()
		attrs := obj.Path("$.data.attributes").Object()

		// The file must be opened on the owner's instance, not the recipient's.
		attrs.Value("instance").String().IsEqual(env.acme.Domain)

		// Dave is read-only on the whole drive: the opening must have been
		// forced read-only, i.e. the returned sharecode must resolve to a
		// share-preview permission (read-only), not a share-interact one.
		sharecode := attrs.Value("sharecode").String().NotEmpty().Raw()
		permObj := eA.GET("/permissions/self").
			WithHeader("Authorization", "Bearer "+sharecode).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()
		permObj.Path("$.data.attributes.type").String().IsEqual("share-preview")
	})

	t.Run("OpenNoteOutOfScopeNotFound", func(t *testing.T) {
		eD.GET("/sharings/drives/"+d1ID+"/notes/"+outsideFileID+"/open").
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(404)
	})

	t.Run("OpenOfficeOutOfScopeNotFound", func(t *testing.T) {
		eD.GET("/sharings/drives/"+d1ID+"/office/"+outsideFileID+"/open").
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(404)
	})

	t.Run("OpenEditorOutOfScopeNotFound", func(t *testing.T) {
		eD.GET("/sharings/drives/"+d1ID+"/editor/"+outsideFileID+"/open").
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(404)
	})

	t.Run("OwnerTokenUnrestricted", func(t *testing.T) {
		eA.GET("/sharings/drives/"+d1ID+"/notes/"+noteID+"/open").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			Expect().Status(200)
	})
}

func TestSharedDriveOpenReadWriteByRecipient(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, _, eD := env.createClients(t)

	// D1: Dave is a read-only member of the whole drive.
	d1ID, d1RootID, _ := createSharedDrive(t, DriveCreationMethodFromFolder,
		env.acme, env.acmeToken, env.tsA.URL, "RW Open D1", "d1",
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: true}})

	// D2: Dave has write access on the nested Writable folder.
	writableDirID := createDirectory(t, eA, d1RootID, "Writable", env.acmeToken)
	d2ID := createDriveOnFolder(t, eA, env.acme, writableDirID, env.acmeToken,
		[]RecipientInfo{{Name: "Dave", Email: "dave@example.net", ReadOnly: false}})

	// The owner creates one note in the writable folder and one at the drive
	// root.
	noteSchema := `{
		"nodes": [
			["doc", { "content": "block+" }],
			["paragraph", { "content": "inline*", "group": "block" }],
			["text", { "group": "inline" }]
		],
		"marks": [],
		"topNode": "doc"
	}`
	createNote := func(dirID, title string) string {
		return eA.POST("/sharings/drives/"+d1ID+"/notes").
			WithHeader("Authorization", "Bearer "+env.acmeToken).
			WithHeader("Content-Type", "application/json").
			WithBytes([]byte(`{
				"data": {
					"type": "io.cozy.notes.documents",
					"attributes": {
						"title": "` + title + `",
						"dir_id": "` + dirID + `",
						"schema": ` + noteSchema + `
					}
				}
			}`)).
			Expect().Status(201).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.data.id").String().NotEmpty().Raw()
	}
	noteInWritableID := createNote(writableDirID, "Writable Note")

	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, d1ID)
	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, d2ID)

	sharecodeType := func(path string, readOnlyQuery bool) string {
		req := eD.GET(path)
		if readOnlyQuery {
			req = req.WithQuery("ReadOnly", "true")
		}
		obj := req.
			WithHeader("Authorization", "Bearer "+env.daveToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()
		attrs := obj.Path("$.data.attributes").Object()
		attrs.Value("instance").String().IsEqual(env.acme.Domain)
		sharecode := attrs.Value("sharecode").String().NotEmpty().Raw()
		permObj := eA.GET("/permissions/self").
			WithHeader("Authorization", "Bearer "+sharecode).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()
		return permObj.Path("$.data.attributes.type").String().Raw()
	}

	t.Run("OpenNoteInWritableFolderReadWrite", func(t *testing.T) {
		codeType := sharecodeType("/sharings/drives/"+d1ID+"/notes/"+noteInWritableID+"/open", false)
		if codeType != "share-interact" {
			t.Errorf("expected share-interact sharecode, got %s", codeType)
		}
	})

	t.Run("ExplicitReadOnlyRespected", func(t *testing.T) {
		codeType := sharecodeType("/sharings/drives/"+d1ID+"/notes/"+noteInWritableID+"/open", true)
		if codeType != "share-preview" {
			t.Errorf("expected share-preview sharecode, got %s", codeType)
		}
	})
}

// TestSharedDriveItemLinks checks that the items served through a drive have
// links that the member can use on their own instance.
func TestSharedDriveItemLinks(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	eA, eB, _ := env.createClients(t)
	prefix := "/sharings/drives/" + env.firstSharingID + "/"
	photoID := createFileWithMime(t, eA, env.meetingsDirID, "photo.jpg", env.acmeToken, "image/jpeg")

	getData := func(e *httpexpect.Expect, token, path string) *httpexpect.Object {
		return e.GET(path).
			WithHeader("Authorization", "Bearer "+token).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Value("data").Object()
	}

	t.Run("a file", func(t *testing.T) {
		data := getData(eB, env.bettyToken, prefix+photoID)
		data.Path("$.links.self").String().IsEqual(prefix + photoID)
		for _, format := range []string{"tiny", "small", "medium", "large"} {
			data.Path("$.links." + format).String().HasPrefix(prefix + photoID + "/thumbnails/")
		}
		data.Path("$.relationships.parent.links.related").String().IsEqual(prefix + env.meetingsDirID)
		data.Path("$.relationships.referenced_by.links.self").String().
			IsEqual(prefix + photoID + "/relationships/references")
	})

	t.Run("a folder and its contents", func(t *testing.T) {
		obj := eB.GET(prefix+env.meetingsDirID).
			WithHeader("Authorization", "Bearer "+env.bettyToken).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object()
		data := obj.Value("data").Object()
		data.Path("$.links.self").String().IsEqual(prefix + env.meetingsDirID)
		data.Path("$.relationships.parent.links.self").String().IsEqual(prefix + env.firstRootDirID)
		data.Path("$.relationships.contents.links.self").String().
			IsEqual(prefix + env.meetingsDirID + "/relationships/contents")
		data.Path("$.relationships.not_synchronized_on.links.self").String().
			IsEqual(prefix + env.meetingsDirID + "/relationships/not_synchronized_on")
		data.Path("$.relationships.referenced_by.links.self").String().
			IsEqual(prefix + env.meetingsDirID + "/relationships/references")

		included := obj.Value("included").Array()
		included.Length().IsEqual(2)
		for _, item := range included.Iter() {
			id := item.Object().Value("id").String().Raw()
			item.Object().Path("$.links.self").String().IsEqual(prefix + id)
		}
	})

	// The parent of the root of a drive is outside the drive.
	t.Run("the root has no parent link for a member", func(t *testing.T) {
		data := getData(eB, env.bettyToken, prefix+env.firstRootDirID)
		parent := data.Path("$.relationships.parent").Object()
		parent.NotContainsKey("links")
		parent.Path("$.data.id").String().IsEqual(consts.RootDirID)
	})

	t.Run("the root has a parent link for the owner", func(t *testing.T) {
		data := getData(eA, env.acmeToken, prefix+env.firstRootDirID)
		data.Path("$.relationships.parent.links.self").String().IsEqual(prefix + consts.RootDirID)
	})

	t.Run("the root file of a file-root drive", func(t *testing.T) {
		rootFileID := createFile(t, eA, "", "root-document.txt", env.acmeToken)
		sharingID, _ := createFileRootSharedDrive(
			t,
			env.acme,
			env.acmeToken,
			env.tsA.URL,
			rootFileID,
			"File-root links drive",
			[]RecipientInfo{{Name: "Betty", Email: "betty@example.net", ReadOnly: false}},
		)
		acceptSharedDriveForBetty(t, env.acme, env.betty, env.tsA.URL, env.tsB.URL, sharingID)
		filePrefix := "/sharings/drives/" + sharingID + "/"

		member := getData(eB, env.bettyToken, filePrefix+rootFileID)
		member.Path("$.links.self").String().IsEqual(filePrefix + rootFileID)
		parent := member.Path("$.relationships.parent").Object()
		parent.NotContainsKey("links")
		parent.Path("$.data.id").String().IsEqual(consts.RootDirID)

		owner := getData(eA, env.acmeToken, filePrefix+rootFileID)
		owner.Path("$.relationships.parent.links.related").String().IsEqual(filePrefix + consts.RootDirID)
	})
}

// TestSharedDriveThumbnailRoute checks that the thumbnail link of a drive item
// works with its secret alone: a plain image request carries no token.
func TestSharedDriveThumbnailRoute(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	env := setupSharedDrivesEnv(t)
	acceptSharedDrive(t, env.acme, env.dave, "Dave", env.tsA.URL, env.tsD.URL, env.firstSharingID)
	eA, eB, eD := env.createClients(t)
	prefix := "/sharings/drives/" + env.firstSharingID + "/"
	photoID := createFileWithMime(t, eA, env.meetingsDirID, "photo.jpg", env.acmeToken, "image/jpeg")

	smallLink := func(e *httpexpect.Expect, token string) string {
		return e.GET(prefix+photoID).
			WithHeader("Authorization", "Bearer "+token).
			Expect().Status(200).
			JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
			Object().Path("$.data.links.small").String().NotEmpty().Raw()
	}

	// The thumbnail may not be generated yet, and the placeholder is then
	// served with a 404: both tell that the secret was accepted.
	expectImage := func(t *testing.T, e *httpexpect.Expect, link string) {
		res := e.GET(link).Expect()
		assert.Contains(t, []int{http.StatusOK, http.StatusNotFound}, res.Raw().StatusCode)
		contentType := res.Header("Content-Type").Raw()
		assert.True(t, strings.HasPrefix(contentType, "image/"), contentType)
	}

	t.Run("a member loads a thumbnail without a token", func(t *testing.T) {
		expectImage(t, eB, smallLink(eB, env.bettyToken))
	})

	t.Run("a read-only member loads a thumbnail without a token", func(t *testing.T) {
		expectImage(t, eD, smallLink(eD, env.daveToken))
	})

	t.Run("a wrong secret is refused", func(t *testing.T) {
		eB.GET(prefix + photoID + "/thumbnails/wrong-secret/small").
			Expect().Status(http.StatusBadRequest)
	})

	t.Run("the secret of another file is refused", func(t *testing.T) {
		link := strings.Replace(smallLink(eB, env.bettyToken), prefix+photoID, prefix+env.checklistID, 1)
		eB.GET(link).Expect().Status(http.StatusBadRequest)
	})
}
