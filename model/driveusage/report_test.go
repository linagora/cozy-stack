package driveusage

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/rabbitmq"
	"github.com/cozy/cozy-stack/pkg/utils"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakePublisher struct {
	requests []rabbitmq.PublishRequest
	err      error
}

func (p *fakePublisher) Publish(_ context.Context, req rabbitmq.PublishRequest) error {
	p.requests = append(p.requests, req)
	return p.err
}

func TestReport(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	ctx := context.Background()
	useSettings(t, map[string]interface{}{"enabled": true})

	t.Run("NamesAMemberByItsDomain", func(t *testing.T) {
		member := newInstance(t, newOrgID(), "")
		kept := writeFile(t, member, "kept.txt", 5)
		_, err := vfs.TrashFile(member.VFS(), writeFile(t, member, "trashed.txt", 3))
		require.NoError(t, err)
		version := vfs.NewVersion(kept)
		version.ByteSize = 2
		require.NoError(t, couchdb.CreateNamedDocWithDB(member, version))

		pub := &fakePublisher{}
		require.NoError(t, report(ctx, pub, member))
		require.Len(t, pub.requests, 1)
		req := pub.requests[0]
		assert.Equal(t, "quota", req.Exchange)
		assert.Equal(t, "storage.usage.reported", req.RoutingKey)
		assert.JSONEq(t, `{
			"app": "drive",
			"account": {"workplaceFqdn": "`+member.Domain+`"},
			"usedBytes": 10,
			"trashAndVersionsBytes": 5,
			"measuredAt": "2026-11-17T10:00:00Z"
		}`, payload(t, req))
	})

	t.Run("NamesTheOrganizationByItsID", func(t *testing.T) {
		orgID := newOrgID()
		org := newInstance(t, orgID, orgID+".cozy.local")
		writeFile(t, org, "team.txt", 4)

		pub := &fakePublisher{}
		require.NoError(t, report(ctx, pub, org))
		require.Len(t, pub.requests, 1)
		assert.JSONEq(t, `{
			"app": "drive",
			"account": {"organizationId": "`+orgID+`"},
			"usedBytes": 4,
			"trashAndVersionsBytes": 0,
			"measuredAt": "2026-11-17T10:00:00Z"
		}`, payload(t, pub.requests[0]))
	})

	t.Run("ReturnsAPublishError", func(t *testing.T) {
		pub := &fakePublisher{err: rabbitmq.ErrPublishNacked}
		err := report(ctx, pub, newInstance(t, newOrgID(), ""))
		require.ErrorIs(t, err, rabbitmq.ErrPublishNacked)
	})

	t.Run("SkipsAnInstanceWithoutOrganization", func(t *testing.T) {
		pub := &fakePublisher{}
		require.NoError(t, report(ctx, pub, newInstance(t, "", "")))
		assert.Empty(t, pub.requests)
	})

	t.Run("SkipsAContextThatDoesNotReport", func(t *testing.T) {
		member := newInstance(t, newOrgID(), "")
		useSettings(t, map[string]interface{}{})
		pub := &fakePublisher{}
		require.NoError(t, report(ctx, pub, member))
		assert.Empty(t, pub.requests)
	})
}

func TestParseSettings(t *testing.T) {
	assert.Equal(t, settings{window: defaultWindow}, parseSettings(nil))
	assert.Equal(t, settings{enabled: true, window: 30 * time.Second}, parseSettings(map[string]interface{}{
		"drive_usage": map[string]interface{}{"enabled": true, "window": "30s"},
	}))
	assert.Equal(t, settings{window: defaultWindow}, parseSettings(map[string]interface{}{
		"drive_usage": map[string]interface{}{"enabled": "yes", "window": "-1s"},
	}))
}

func TestSettingsOfAContextThatIsNotAMap(t *testing.T) {
	contexts := config.GetConfig().Contexts
	t.Cleanup(func() { config.GetConfig().Contexts = contexts })
	config.GetConfig().Contexts = map[string]interface{}{"bad": "oops"}
	assert.Equal(t, settings{window: defaultWindow}, settingsOf(&instance.Instance{ContextName: "bad"}))
}

// payload returns the JSON of the report, with a fixed measuredAt once it is
// checked to be the time of the report.
func payload(t *testing.T, req rabbitmq.PublishRequest) string {
	t.Helper()
	msg := req.Payload.(rabbitmq.StorageUsageReportedMessage)
	assert.WithinDuration(t, time.Now(), msg.MeasuredAt, time.Minute)
	msg.MeasuredAt = time.Date(2026, 11, 17, 10, 0, 0, 0, time.UTC)
	body, err := json.Marshal(msg)
	require.NoError(t, err)
	return string(body)
}

// useSettings sets the drive_usage settings of the default context for the
// test.
func useSettings(t *testing.T, driveUsage map[string]interface{}) {
	t.Helper()
	contexts := config.GetConfig().Contexts
	t.Cleanup(func() { config.GetConfig().Contexts = contexts })
	config.GetConfig().Contexts = map[string]interface{}{
		config.DefaultInstanceContext: map[string]interface{}{"drive_usage": driveUsage},
	}
}

func newOrgID() string {
	return strings.ToLower("org" + utils.RandomString(10))
}

// newInstance returns an instance of the organization, or of no organization
// when orgID is empty, on a random domain when domain is empty.
func newInstance(t *testing.T, orgID, domain string) *instance.Instance {
	t.Helper()
	return testutils.NewSetup(t, t.Name()).GetTestInstance(&lifecycle.Options{OrgID: orgID, Domain: domain})
}

func writeFile(t *testing.T, inst *instance.Instance, name string, size int) *vfs.FileDoc {
	t.Helper()
	doc, err := vfs.NewFileDoc(name, consts.RootDirID, int64(size), nil,
		"text/plain", "text", time.Now(), false, false, false, nil)
	require.NoError(t, err)
	f, err := inst.VFS().CreateFile(doc, nil)
	require.NoError(t, err)
	_, err = f.Write(bytes.Repeat([]byte("a"), size))
	require.NoError(t, err)
	require.NoError(t, f.Close())
	return doc
}
