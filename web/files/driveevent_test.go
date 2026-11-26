package files

import (
	"net/url"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/driveevent"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/oauth"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/cozy/cozy-stack/web/errors"
	"github.com/gavv/httpexpect/v2"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type driveEventsEnv struct {
	inst *instance.Instance
	e    *httpexpect.Expect
	// person stands for the owner: a client of the desktop kind.
	person string
	// client is an OAuth client that does not stand for a person.
	client string
	seen   map[string]bool
}

func driveEventsSetup(t *testing.T) *driveEventsEnv {
	t.Helper()
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	setup := testutils.NewSetup(t, t.Name())
	config.GetConfig().Fs.URL = &url.URL{Scheme: "file", Host: "localhost", Path: t.TempDir()}

	conf := config.GetConfig()
	contexts, rabbitMQ := conf.Contexts, conf.RabbitMQ.Enabled
	t.Cleanup(func() { conf.Contexts, conf.RabbitMQ.Enabled = contexts, rabbitMQ })
	conf.Contexts = map[string]interface{}{
		config.DefaultInstanceContext: map[string]interface{}{
			"drive_activity": map[string]interface{}{"file_events": true},
		},
	}
	// The jobs are pushed; the stack of the tests publishes them nowhere.
	conf.RabbitMQ.Enabled = true

	inst := setup.GetTestInstance()
	inst.OIDCUUID = "6208ad54-5683-1041-8c8f-c9e6dccfd4ac"
	require.NoError(t, instance.Update(inst))

	_, token := setup.GetTestClient(consts.Files)
	desktop := &oauth.Client{
		RedirectURIs: []string{"http://localhost/oauth/callback"},
		ClientName:   "desktop-drive-events",
		ClientKind:   "desktop",
		SoftwareID:   "github.com/cozy/cozy-stack/testing/desktop",
	}
	require.Nil(t, desktop.Create(inst, oauth.NotPending))
	person, err := inst.MakeJWT(consts.AccessTokenAudience, desktop.ClientID, consts.Files, "", time.Now())
	require.NoError(t, err)

	ts := setup.GetTestServer("/files", Routes)
	ts.Config.Handler.(*echo.Echo).HTTPErrorHandler = errors.ErrorHandler
	t.Cleanup(ts.Close)

	return &driveEventsEnv{
		inst:   inst,
		e:      testutils.CreateTestClient(t, ts.URL),
		person: person,
		client: token,
		seen:   map[string]bool{},
	}
}

// newEvents returns the events pushed since the last call.
func (env *driveEventsEnv) newEvents(t *testing.T) []driveevent.EventMessage {
	t.Helper()
	jobs, err := job.GetAllJobs(env.inst)
	require.NoError(t, err)
	var events []driveevent.EventMessage
	for _, j := range jobs {
		if j.WorkerType != driveevent.WorkerPublish || env.seen[j.ID()] {
			continue
		}
		env.seen[j.ID()] = true
		var msg driveevent.EventMessage
		require.NoError(t, j.Message.Unmarshal(&msg))
		events = append(events, msg)
	}
	return events
}

func (env *driveEventsEnv) onlyEvent(t *testing.T, eventType string) driveevent.EventMessage {
	t.Helper()
	events := env.newEvents(t)
	require.Len(t, events, 1)
	assert.Equal(t, eventType, events[0].Event.Type)
	return events[0]
}

func (env *driveEventsEnv) upload(token, dirID, name string) *httpexpect.Request {
	return env.e.POST("/files/"+dirID).
		WithQuery("Name", name).
		WithQuery("Type", "file").
		WithHeader("Content-Type", "text/plain").
		WithHeader("Authorization", "Bearer "+token).
		WithBytes([]byte("foo"))
}

func idOf(res *httpexpect.Response) string {
	return res.JSON(httpexpect.ContentOpts{MediaType: "application/vnd.api+json"}).
		Object().Path("$.data.id").String().NotEmpty().Raw()
}

func TestDriveEvents(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	env := driveEventsSetup(t)
	uuid := env.inst.OIDCUUID

	t.Run("FileCreatedByTheOwnerInPerson", func(t *testing.T) {
		id := idOf(env.upload(env.person, "", "by-person.txt").Expect().Status(201))
		msg := env.onlyEvent(t, rabbitmq.RoutingKeyDriveFileCreated)
		assert.Equal(t, id, msg.Event.ID)
		assert.Equal(t, uuid, msg.Event.TwakeActorID)
		assert.Equal(t, id, msg.Data.Object.ID)
		assert.Equal(t, consts.RootDirID, msg.Data.Object.Folder.ID)
		assert.Equal(t, []driveevent.Recipient{{UUID: uuid, Reason: "owner"}}, msg.Data.Recipients)
	})

	t.Run("FileCreatedByAClientThatIsNoPerson", func(t *testing.T) {
		env.upload(env.client, "", "by-client.txt").Expect().Status(201)
		msg := env.onlyEvent(t, rabbitmq.RoutingKeyDriveFileCreated)
		assert.Empty(t, msg.Event.TwakeActorID)
	})

	t.Run("FileCreatedThroughASharingLink", func(t *testing.T) {
		dirID := idOf(env.e.POST("/files/").
			WithQuery("Name", "drop").
			WithQuery("Type", "directory").
			WithHeader("Authorization", "Bearer "+env.person).
			Expect().Status(201))
		env.newEvents(t)

		code, err := env.inst.MakeJWT(consts.ShareAudience, "drop", consts.Files, "", time.Now())
		require.NoError(t, err)
		rules := permission.Set{permission.Rule{
			Type:   consts.Files,
			Verbs:  permission.Verbs(permission.GET, permission.POST),
			Values: []string{dirID},
		}}
		expires := time.Now().Add(2 * time.Minute)
		_, err = permission.CreateShareSet(env.inst,
			&permission.Permission{Type: "app", Permissions: rules},
			"", map[string]string{"drop": code}, nil,
			permission.Permission{Permissions: rules}, &expires, false)
		require.NoError(t, err)

		env.upload(code, dirID, "dropped.txt").Expect().Status(201)
		msg := env.onlyEvent(t, rabbitmq.RoutingKeyDriveFileCreated)
		assert.Empty(t, msg.Event.TwakeActorID)
		assert.Equal(t, dirID, msg.Data.Object.Folder.ID)
	})

	t.Run("FileUpdatedAndDeleted", func(t *testing.T) {
		id := idOf(env.upload(env.person, "", "to-update.txt").Expect().Status(201))
		env.newEvents(t)

		env.e.PUT("/files/"+id).
			WithHeader("Content-Type", "text/plain").
			WithHeader("Authorization", "Bearer "+env.person).
			WithBytes([]byte("bar")).
			Expect().Status(200)
		msg := env.onlyEvent(t, rabbitmq.RoutingKeyDriveFileUpdated)
		assert.Equal(t, id, msg.Data.Object.ID)
		assert.Equal(t, uuid, msg.Event.TwakeActorID)

		env.e.DELETE("/files/"+id).
			WithHeader("Authorization", "Bearer "+env.client).
			Expect().Status(200)
		msg = env.onlyEvent(t, rabbitmq.RoutingKeyDriveFileDeleted)
		assert.Equal(t, id, msg.Data.Object.ID)
		// The folder it was in, not the trash.
		assert.Equal(t, consts.RootDirID, msg.Data.Object.Folder.ID)
		assert.Empty(t, msg.Event.TwakeActorID)
	})

	t.Run("NothingForAFailedUpload", func(t *testing.T) {
		env.upload(env.person, "no-such-dir", "lost.txt").Expect().Status(404)
		assert.Empty(t, env.newEvents(t))
	})

	t.Run("NothingForAFailedUpdateOrDeletion", func(t *testing.T) {
		env.e.PUT("/files/no-such-file").
			WithHeader("Content-Type", "text/plain").
			WithHeader("Authorization", "Bearer "+env.person).
			WithBytes([]byte("bar")).
			Expect().Status(404)
		env.e.DELETE("/files/no-such-file").
			WithHeader("Authorization", "Bearer "+env.person).
			Expect().Status(404)
		assert.Empty(t, env.newEvents(t))
	})
}
