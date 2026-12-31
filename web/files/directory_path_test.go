package files

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	build "github.com/cozy/cozy-stack/pkg/config"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/cozy/cozy-stack/web/errors"
	"github.com/cozy/cozy-stack/web/middlewares"
	_ "github.com/cozy/cozy-stack/worker/mails"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDirectoryPathAuthorization(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance()
	_, writable := setup.GetTestClient(consts.Files)
	_, readOnly := setup.GetTestClient(consts.Files + ":GET")
	_, scoped := setup.GetTestClient(consts.Files + ":ALL:some-folder")
	ts := setup.GetTestServer("/files", Routes)
	ts.Config.Handler.(*echo.Echo).HTTPErrorHandler = errors.ErrorHandler
	t.Cleanup(ts.Close)
	e := testutils.CreateTestClient(t, ts.URL)
	for _, token := range []string{"", readOnly, scoped} {
		status := http.StatusForbidden
		if token == "" {
			status = http.StatusUnauthorized
		}
		for _, recursive := range []bool{false, true} {
			e.POST("/files/").WithQuery("Type", "directory").WithQuery("Path", "/blocked/child").
				WithQuery("Recursive", recursive).WithHeader("Authorization", "Bearer "+token).
				Expect().Status(status)
		}
	}
	exists, err := vfs.DirExists(inst.VFS(), "/blocked")
	require.NoError(t, err)
	assert.False(t, exists)
	e.POST("/files/").WithQuery("Type", "directory").WithQuery("Path", "/allowed/child").
		WithQuery("Recursive", true).WithHeader("Authorization", "Bearer "+writable).
		Expect().Status(http.StatusCreated)
	e.POST("/files/").WithQuery("Type", "directory").WithQuery("Path", "/allowed/child").
		WithQuery("Recursive", true).Expect().Status(http.StatusUnauthorized)
}

// The visitor of a link asks for a folder by its path: the owner gets a mail
// when the request creates it, and none when it already exists.
func TestDirectoryPathNotifiesOnlyItsCreation(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required")
	}
	config.UseTestFile(t)
	// The app of the link is not installed, which only a dev build accepts.
	mode := build.BuildMode
	build.BuildMode = build.ModeDev
	t.Cleanup(func() { build.BuildMode = mode })
	config.GetConfig().Contexts = map[string]interface{}{
		config.DefaultInstanceContext: map[string]interface{}{
			"sharing_notifications": map[string]interface{}{"enabled": true},
		},
	}
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	inst := setup.GetTestInstance(&lifecycle.Options{Email: "owner@example.net"})
	ts := setup.GetTestServer("/files", Routes)
	ts.Config.Handler.(*echo.Echo).HTTPErrorHandler = errors.ErrorHandler
	t.Cleanup(ts.Close)
	e := testutils.CreateTestClient(t, ts.URL)

	rules := permission.Set{{Type: consts.Files, Verbs: permission.ALL}}
	code, err := inst.CreateShareCode("link", "")
	require.NoError(t, err)
	_, err = permission.CreateShareSet(inst, &permission.Permission{Type: permission.TypeWebapp, Permissions: rules},
		consts.Apps+"/drive", map[string]string{"link": code}, nil, permission.Permission{Permissions: rules}, nil, false)
	require.NoError(t, err)

	// mails gives the names of the folders told to the owner.
	mails := func() []string {
		jobs, err := job.GetAllJobs(inst)
		assert.NoError(t, err)
		var names []string
		for _, j := range jobs {
			var msg struct {
				Template string                    `json:"template_name"`
				Values   struct{ FileName string } `json:"template_values"`
			}
			if j.WorkerType == "sendmail" && json.Unmarshal(j.Message, &msg) == nil && msg.Template == "sharing_file_changed" {
				names = append(names, msg.Values.FileName)
			}
		}
		return names
	}
	for _, path := range []string{"/new/one", "/new/one", "/new/two"} {
		e.POST("/files/").WithQuery("Type", "directory").WithQuery("Path", path).
			WithQuery("Recursive", true).WithHeader("Authorization", "Bearer "+code).
			Expect().Status(http.StatusCreated)
	}
	require.Eventually(t, func() bool { return len(mails()) >= 2 }, 5*time.Second, 50*time.Millisecond)
	// The mails are sent in the background: leave time for one too many.
	time.Sleep(300 * time.Millisecond)
	assert.ElementsMatch(t, []string{"one", "two"}, mails())
}

func TestSharedDirectoryRejectsAbsolutePath(t *testing.T) {
	c := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/?Path=/outside&Recursive=true", nil),
		httptest.NewRecorder())
	middlewares.SetInstance(c, &instance.Instance{})
	middlewares.ForcePermission(c, &permission.Permission{Permissions: permission.Set{{Type: consts.Files}}})
	// A nil VFS also ensures the request is rejected before touching the owner's files.
	_, err := createDirHandler(c, nil, &sharing.Sharing{})
	require.Error(t, err)
}
