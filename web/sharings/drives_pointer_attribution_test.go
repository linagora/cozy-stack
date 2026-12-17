package sharings_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/oauth"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/pkg/realtime"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

func TestSharedDrivePointerRenameAttribution(t *testing.T) {
	if testing.Short() {
		t.Skip("requires CouchDB and RabbitMQ")
	}
	const org = "pointer-attribution-org"
	var fixture atomic.Pointer[pointerRenameFixture]
	env := setupSharedDrivesEnvWithOwnerOptions(t,
		&lifecycle.Options{OrgID: org, ContextName: config.DefaultInstanceContext},
		observePointerRename(&fixture),
	)
	var cases []*pointerRenameFixture
	t.Cleanup(func() {
		// Close waits for both handlers, including the owner behind the HTTP proxy.
		env.tsB.Close()
		env.tsA.Close()
		for _, tc := range cases {
			require.Equal(t, int32(1), tc.count.Load(), tc.name)
		}
	})
	require.Equal(t, org, env.acme.OrgID)
	require.False(t, env.acme.IsOrganizationInstance())

	file, err := env.acme.VFS().FileByID(env.checklistID)
	require.NoError(t, err)
	// Seed the protected identity as a trusted writer; this test exercises rename, not creation.
	file.Mime = "application/vnd.twake.docs"
	file.Pointer = &vfs.Pointer{ExternalID: "docs-checklist"}
	require.NoError(t, couchdb.UpdateDoc(env.acme, file))
	path := "/sharings/drives/" + env.firstSharingID + "/" + file.ID()
	recipientDrive, err := sharing.FindSharing(env.betty, env.firstSharingID)
	require.NoError(t, err)
	require.NotEmpty(t, recipientDrive.Credentials)
	driveToken := recipientDrive.Credentials[0].DriveToken
	require.NotEmpty(t, driveToken)
	memberToken := pointerRenamePersonToken(t, env.betty)

	node := testutils.StartRabbitMQ(t, false, false)
	conn, ch := testutils.CreateRabbitConnection(t, node)
	defer conn.Close()
	const queue = "twake-docs-side-service.drive-events." + org
	_, err = ch.QueueDeclare(queue, false, true, true, false, nil)
	require.NoError(t, err)
	broker := rabbitmq.NewRabbitMQConnection(node.AMQPURL)
	defer broker.Close()
	service := &rabbitmq.RabbitMQService{Managers: map[string]*rabbitmq.RabbitMQManager{
		env.acme.ContextName: rabbitmq.NewRabbitMQManager(broker, nil),
	}}

	for _, tc := range []struct {
		name, ownerURL, token, wantActor, serverURL string
		wantDriveTokenAtIngress                     bool
	}{
		{"direct-owner", "", pointerRenamePersonToken(t, env.acme), env.acme.Domain, env.tsA.URL, false},
		{"same-stack-member", "http://" + env.acme.Domain, memberToken, env.betty.Domain, env.tsB.URL, false},
		{"same-stack-app-without-session", "http://" + env.acme.Domain, env.bettyToken, "", env.tsB.URL, false},
		{"http-proxy-drive-token-only", env.tsA.URL, memberToken, "", env.tsB.URL, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.ownerURL != "" {
				recipientDrive.Members[0].Instance = tc.ownerURL
				require.NoError(t, couchdb.UpdateDoc(env.betty, recipientDrive))
			}
			// Changing the extension would recalculate the MIME and leave pointer capture.
			name := tc.name + ".txt"
			body := fmt.Sprintf(`{"data":{"type":"io.cozy.files","id":%q,"attributes":{"name":%q}}}`, file.ID(), name)
			current := &pointerRenameFixture{
				owner: env.acme, name: tc.name, path: path, id: file.ID(), driveToken: driveToken,
				first: make(chan pointerRenameObservation, 1),
			}
			cases = append(cases, current)
			fixture.Store(current)
			newSharingExpect(t, tc.serverURL).PATCH(path).
				WithHeader("Authorization", "Bearer "+tc.token).
				WithHeader("Content-Type", "application/vnd.api+json").
				WithBytes([]byte(body)).Expect().Status(http.StatusOK)

			var observed pointerRenameObservation
			select {
			case observed = <-current.first:
			case <-time.After(5 * time.Second):
				t.Fatal("no capture on the server that performed the rename")
			}
			require.NoError(t, observed.err)
			require.Equal(t, tc.wantDriveTokenAtIngress, observed.driveTokenAtIngress)
			require.True(t, observed.complete)
			require.Len(t, observed.events, 1)
			saved, err := env.acme.VFS().FileByID(file.ID())
			require.NoError(t, err)
			require.Equal(t, name, saved.DocName)
			require.NotEqual(t, file.Rev(), saved.Rev())
			file = saved

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			require.NoError(t, service.PublishDriveEventToDocs(ctx, env.acme, org, observed.events[0]))
			msg, ok, err := ch.Get(queue, true)
			require.NoError(t, err)
			require.True(t, ok)
			require.Equal(t, queue, msg.RoutingKey)
			var received struct {
				Type       string          `json:"type"`
				TwakeActor json.RawMessage `json:"twakeactor"`
				Data       struct {
					ID         string `json:"id"`
					Revision   string `json:"rev"`
					Instance   string `json:"instance"`
					ExternalID string `json:"external_id"`
					Name       string `json:"name"`
				} `json:"data"`
			}
			require.NoError(t, json.Unmarshal(msg.Body, &received))
			require.Equal(t, "com.twake.drive.file.updated.v1", received.Type)
			require.Equal(t, saved.ID(), received.Data.ID)
			require.Equal(t, saved.Rev(), received.Data.Revision)
			require.Equal(t, env.acme.Domain, received.Data.Instance)
			require.Equal(t, "docs-checklist", received.Data.ExternalID)
			require.Equal(t, name, received.Data.Name)
			if tc.wantActor == "" {
				require.Nil(t, received.TwakeActor, "an unidentifiable writer has no actor on the wire")
			} else {
				want, err := json.Marshal(tc.wantActor)
				require.NoError(t, err)
				require.Equal(t, json.RawMessage(want), received.TwakeActor)
			}
		})
	}
}

type pointerRenameFixture struct {
	owner                      *instance.Instance
	name, path, id, driveToken string
	first                      chan pointerRenameObservation
	count                      atomic.Int32
}

func (f *pointerRenameFixture) record(observation pointerRenameObservation) {
	if f.count.Add(1) == 1 {
		f.first <- observation
	}
}

type pointerRenameObservation struct {
	events              []rabbitmq.CloudEvent
	complete            bool
	driveTokenAtIngress bool
	err                 error
}

// The fixture bridges the real rename's persisted revisions into the inactive
// projection, in the context that served the write. It does not install a
// production capture or treat realtime as an authorized source of Docs events.
func observePointerRename(armed *atomic.Pointer[pointerRenameFixture]) func(*echo.Echo) *echo.Echo {
	return func(server *echo.Echo) *echo.Echo {
		server.Use(func(next echo.HandlerFunc) echo.HandlerFunc {
			return func(c echo.Context) error {
				fixture := armed.Load()
				if fixture == nil || c.Request().Method != http.MethodPatch || c.Request().URL.Path != fixture.path {
					return next(c)
				}
				driveTokenAtIngress := middlewares.GetRequestToken(c) == fixture.driveToken
				before, readErr := fixture.owner.VFS().FileByID(fixture.id)
				err := next(c)
				serving, _ := middlewares.GetInstanceSafe(c)
				if err != nil || c.Response().Status != http.StatusOK || serving == nil || serving.Domain != fixture.owner.Domain {
					return err
				}
				if readErr != nil {
					fixture.record(pointerRenameObservation{err: readErr})
					return nil
				}
				after, readErr := fixture.owner.VFS().FileByID(fixture.id)
				if readErr != nil {
					fixture.record(pointerRenameObservation{err: readErr})
					return nil
				}
				capture := middlewares.NewDocsPointerCapture(c)
				if capture == nil {
					fixture.record(pointerRenameObservation{err: fmt.Errorf("no capture for %s", serving.Domain)})
					return nil
				}
				capture.ObserveCommittedWrite(realtime.EventUpdate, after, before)
				events, complete := capture.Events()
				fixture.record(pointerRenameObservation{events: events, complete: complete, driveTokenAtIngress: driveTokenAtIngress})
				return nil
			}
		})
		return server
	}
}

func pointerRenamePersonToken(t *testing.T, inst *instance.Instance) string {
	t.Helper()
	client := oauth.Client{
		RedirectURIs: []string{"http://localhost/oauth/callback"},
		ClientName:   "pointer-rename-attribution",
		ClientKind:   "desktop",
		SoftwareID:   "github.com/cozy/cozy-stack/testing/pointer-rename-attribution",
	}
	require.Nil(t, client.Create(inst, oauth.NotPending))
	token, err := inst.MakeJWT(consts.AccessTokenAudience, client.ClientID, consts.Files, "", time.Now())
	require.NoError(t, err)
	return token
}
