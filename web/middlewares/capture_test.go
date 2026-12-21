package middlewares_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cozy/cozy-stack/model/capture"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/session"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/cozy/cozy-stack/web/middlewares"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCaptureActorFromMemberKeepsTheNameOfTheOwner(t *testing.T) {
	member := &sharing.Member{Name: "Bob", PublicName: "Alice", Email: "bob@example.net", Instance: "https://bob.example.net"}
	assert.Equal(t,
		capture.Actor{Name: "Bob", Email: "bob@example.net", Domain: "bob.example.net"},
		middlewares.CaptureActorFromMember(member))
}

func TestOriginFromReqOfAnUnnamedActor(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	sess, err := session.New(inst, session.LongRun, "")
	require.NoError(t, err)

	link := &permission.Permission{PID: "link-id", Type: permission.TypeShareByLink}
	preview := &permission.Permission{Type: permission.TypeSharePreview, SourceID: consts.Sharings + "/sharing-id"}
	interact := &permission.Permission{Type: permission.TypeShareInteract, SourceID: consts.Sharings + "/sharing-id"}
	anonymous := &middlewares.Actor{Kind: vfs.TrashedByKindAnonymousShare}
	bob := &sharing.Member{Name: "Bob", Email: "bob@example.net", Instance: "https://bob.example.net", Status: sharing.MemberStatusReady}
	invited := &sharing.Member{Name: "Bob", Email: "bob@example.net", Status: sharing.MemberStatusPendingInvitation}
	throughLink := capture.Via{Type: capture.ViaLink, ID: "link-id"}
	throughSharing := capture.Via{Type: capture.ViaSharing, ID: "sharing-id"}

	cli := &permission.Permission{Type: permission.TypeCLI}
	ownerCtx := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/files/", nil), httptest.NewRecorder())
	require.NoError(t, middlewares.ResolveRequestActor(ownerCtx, inst, cli))
	owner, _ := middlewares.GetActor(ownerCtx)

	for name, test := range map[string]struct {
		pdoc     *permission.Permission
		actor    *middlewares.Actor
		sess     *session.Session
		member   *sharing.Member
		expected *capture.Origin
	}{
		"visitor of a link": {link, anonymous, nil, nil,
			&capture.Origin{Actor: capture.Actor{Anonymous: true}, Via: throughLink}},
		"owner on their own link": {link, anonymous, sess, nil,
			&capture.Origin{Actor: capture.Actor{Domain: inst.Domain, Owner: true}, Via: throughLink}},
		"owner with a CLI token, which stands for no person": {cli, owner, nil, nil,
			&capture.Origin{Actor: capture.Actor{Domain: inst.Domain, Owner: true, Service: true}}},
		"preview not accepted": {preview, anonymous, nil, invited,
			&capture.Origin{Actor: capture.Actor{Anonymous: true}, Via: throughSharing}},
		"drive code used for the visitor of a link": {interact, anonymous, nil, bob,
			&capture.Origin{Actor: middlewares.CaptureActorFromMember(bob), Via: throughSharing}},
		"no actor": {link, nil, nil, nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			c := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/files/", nil), httptest.NewRecorder())
			middlewares.SetInstance(c, inst)
			middlewares.ForcePermission(c, test.pdoc)
			middlewares.SetActor(c, test.actor)
			if test.sess != nil {
				c.Set("session", test.sess)
			}
			c.Set("share_code_member", sharing.CodeMember{Member: test.member})
			assert.Equal(t, test.expected, middlewares.OriginFromReq(c))
		})
	}
}
