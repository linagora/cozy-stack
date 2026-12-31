package middlewares

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/model/oauth"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/model/sharing"
	"github.com/cozy/cozy-stack/model/vfs"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

func TestResolveRequestActor(t *testing.T) {
	e := echo.New()
	req := httptest.NewRequest("GET", "/", nil)
	rec := httptest.NewRecorder()
	c := e.NewContext(req, rec)
	inst := &instance.Instance{Domain: "alice.cozy.local"}

	t.Run("AnonymousShare", func(t *testing.T) {
		err := ResolveRequestActor(c, inst, &permission.Permission{Type: permission.TypeShareByLink})
		require.NoError(t, err)

		actor, ok := GetActor(c)
		require.True(t, ok)
		require.Equal(t, vfs.TrashedByKindAnonymousShare, actor.Kind)
		require.Empty(t, actor.displayName)
		require.Empty(t, actor.Domain)
		require.Nil(t, actor.Instance)
		require.False(t, actor.Person)
	})

	t.Run("RegisterHasNoActor", func(t *testing.T) {
		err := ResolveRequestActor(c, inst, &permission.Permission{Type: permission.TypeRegister})
		require.NoError(t, err)

		_, ok := GetActor(c)
		require.False(t, ok)
	})
}

func TestRequestAttribution(t *testing.T) {
	e := echo.New()
	const ownerDomain = "alice.cozy.local"
	for _, tc := range []struct {
		name          string
		orgID         string
		perm          *permission.Permission
		claims        permission.Claims
		member        *sharing.Member
		wantOrigin    ActorOrigin
		wantDomain    string
		wantActorKind string
	}{
		{name: "owner", perm: &permission.Permission{Type: permission.TypeWebapp}, claims: permission.Claims{SessionID: "session"}, wantOrigin: ActorOwner, wantDomain: ownerDomain},
		{name: "organization instance with session", orgID: "alice", perm: &permission.Permission{Type: permission.TypeWebapp}, claims: permission.Claims{SessionID: "session"}, wantOrigin: ActorUnknown},
		{name: "app without session", perm: &permission.Permission{Type: permission.TypeWebapp}, wantOrigin: ActorNonPerson},
		{name: "konnector", perm: &permission.Permission{Type: permission.TypeKonnector}, wantOrigin: ActorNonPerson},
		{name: "CLI", perm: &permission.Permission{Type: permission.TypeCLI}, wantOrigin: ActorNonPerson},
		{name: "share by link", perm: &permission.Permission{Type: permission.TypeShareByLink}, wantOrigin: ActorLink},
		{name: "preview without member", perm: &permission.Permission{Type: permission.TypeSharePreview}, wantOrigin: ActorUnknown},
		{name: "preview invitation pending", perm: &permission.Permission{Type: permission.TypeSharePreview}, member: &sharing.Member{Status: sharing.MemberStatusPendingInvitation}, wantOrigin: ActorUnknown, wantActorKind: vfs.TrashedByKindAnonymousShare},
		{name: "preview without instance", perm: &permission.Permission{Type: permission.TypeSharePreview}, member: &sharing.Member{Status: sharing.MemberStatusReady}, wantOrigin: ActorUnknown},
		{name: "no permission", wantOrigin: ActorUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := e.NewContext(httptest.NewRequest("GET", "/", nil), httptest.NewRecorder())
			inst := &instance.Instance{Domain: ownerDomain, OrgID: tc.orgID}
			SetInstance(c, inst)
			c.Set("claims", tc.claims)
			c.Set(contextShareCodeMember, sharing.CodeMember{Member: tc.member})
			require.NoError(t, ResolveRequestActor(c, inst, tc.perm))
			origin, domain := RequestAttribution(c)
			require.Equal(t, tc.wantOrigin, origin)
			require.Equal(t, tc.wantDomain, domain)
			if tc.wantActorKind != "" {
				actor, ok := GetActor(c)
				require.True(t, ok)
				require.Equal(t, tc.wantActorKind, actor.Kind)
			}
		})
	}
}

func TestActorSharePreview(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	alice := testutils.NewSetup(t, t.Name()+"-alice").GetTestInstance()
	bob := testutils.NewSetup(t, t.Name()+"-bob").GetTestInstance()

	const bobEmail = "bob@example.net"

	newPreview := func(t *testing.T, status, memberInstance string) *permission.Permission {
		t.Helper()
		s := &sharing.Sharing{
			Active: true,
			Owner:  true,
			Rules: []sharing.Rule{{
				Title:   "test",
				DocType: consts.Files,
				Values:  []string{"some-file-id"},
			}},
			Members: []sharing.Member{
				{Status: sharing.MemberStatusOwner, Instance: "https://" + alice.Domain},
				{Status: status, Email: bobEmail, Instance: memberInstance},
			},
		}
		require.NoError(t, couchdb.CreateDoc(alice, s))
		perms, err := s.CreatePreviewPermissions(alice)
		require.NoError(t, err)
		return perms
	}

	newContext := func(token string) echo.Context {
		req := httptest.NewRequest("GET", "/", nil)
		if token != "" {
			req.Header.Set(echo.HeaderAuthorization, "Bearer "+token)
		}
		c := echo.New().NewContext(req, httptest.NewRecorder())
		c.Set("instance", alice)
		return c
	}

	// resolve goes through GetPermission, as a request does.
	resolve := func(t *testing.T, token string) *Actor {
		t.Helper()
		c := newContext(token)
		_, err := GetPermission(c)
		require.NoError(t, err)
		actor, ok := GetActor(c)
		require.True(t, ok)
		return actor
	}

	requireAnonymous := func(t *testing.T, actor *Actor, msg ...interface{}) {
		t.Helper()
		require.Equal(t, vfs.TrashedByKindAnonymousShare, actor.Kind, msg...)
		require.False(t, actor.Person, msg...)
		require.Nil(t, actor.Instance, msg...)
		require.Empty(t, actor.displayName, msg...)
		require.Empty(t, actor.Domain, msg...)
	}

	t.Run("NotAcceptedIsAnonymous", func(t *testing.T) {
		for _, status := range []string{
			sharing.MemberStatusMailNotSent,
			sharing.MemberStatusPendingInvitation,
			sharing.MemberStatusSeen,
		} {
			perms := newPreview(t, status, "https://"+bob.Domain)
			c := newContext(perms.Codes[bobEmail])
			_, err := GetPermission(c)
			require.NoError(t, err)
			actor, ok := GetActor(c)
			require.True(t, ok)
			requireAnonymous(t, actor, status)
			origin, domain := RequestAttribution(c)
			require.Equal(t, ActorUnknown, origin, status)
			require.Empty(t, domain, status)
		}
	})

	t.Run("AcceptedLocalMemberIsPerson", func(t *testing.T) {
		perms := newPreview(t, sharing.MemberStatusReady, "https://"+bob.Domain)
		actor := resolve(t, perms.Codes[bobEmail])
		require.True(t, actor.Person)
		require.Equal(t, vfs.TrashedByKindMember, actor.Kind)
		require.Equal(t, bob.Domain, actor.Domain)
		require.NotNil(t, actor.Instance)
		require.Equal(t, bob.Domain, actor.Instance.Domain)
	})

	t.Run("ShortCodeFindsTheMember", func(t *testing.T) {
		perms := newPreview(t, sharing.MemberStatusReady, "https://"+bob.Domain)
		actor := resolve(t, perms.ShortCodes[bobEmail])
		require.True(t, actor.Person)
		require.NotNil(t, actor.Instance)
		require.Equal(t, bob.Domain, actor.Instance.Domain)
	})

	t.Run("AcceptedRemoteMemberHasNoInstance", func(t *testing.T) {
		perms := newPreview(t, sharing.MemberStatusReady, "https://ghost.example.net")
		c := newContext(perms.Codes[bobEmail])
		_, err := GetPermission(c)
		require.NoError(t, err)
		actor, ok := GetActor(c)
		require.True(t, ok)
		require.True(t, actor.Person)
		require.Equal(t, "ghost.example.net", actor.Domain)
		require.Nil(t, actor.Instance)
		origin, domain := RequestAttribution(c)
		require.Equal(t, ActorMember, origin)
		require.Equal(t, "ghost.example.net", domain)
	})

	t.Run("NoMatchingMemberIsAnonymous", func(t *testing.T) {
		perms := newPreview(t, sharing.MemberStatusReady, "https://"+bob.Domain)
		c := newContext("not-the-code-of-a-member")
		require.NoError(t, ResolveRequestActor(c, alice, perms))
		actor, ok := GetActor(c)
		require.True(t, ok)
		requireAnonymous(t, actor)
	})

	t.Run("NoTokenIsAnonymous", func(t *testing.T) {
		perms := newPreview(t, sharing.MemberStatusReady, "https://"+bob.Domain)
		c := newContext("")
		require.NoError(t, ResolveRequestActor(c, alice, perms))
		actor, ok := GetActor(c)
		require.True(t, ok)
		requireAnonymous(t, actor)
	})

	t.Run("ShareByLinkStaysAnonymous", func(t *testing.T) {
		perms := newPreview(t, sharing.MemberStatusReady, "https://"+bob.Domain)
		c := newContext(perms.Codes[bobEmail])
		require.NoError(t, ResolveRequestActor(c, alice, &permission.Permission{
			Type:     permission.TypeShareByLink,
			SourceID: perms.SourceID,
		}))
		actor, ok := GetActor(c)
		require.True(t, ok)
		requireAnonymous(t, actor)
	})
}

// newMemberSharing creates a sharing of owner with a single recipient.
func newMemberSharing(t *testing.T, owner *instance.Instance, status, email, memberInstance string) *sharing.Sharing {
	t.Helper()
	s := &sharing.Sharing{
		Active: true,
		Owner:  true,
		Rules: []sharing.Rule{{
			Title:   "test",
			DocType: consts.Files,
			Values:  []string{"some-file-id"},
		}},
		Members: []sharing.Member{
			{Status: sharing.MemberStatusOwner, Instance: "https://" + owner.Domain},
			{Status: status, Email: email, Instance: memberInstance},
		},
	}
	require.NoError(t, couchdb.CreateDoc(owner, s))
	return s
}

func recipientInteractCode(t *testing.T, owner *instance.Instance, s *sharing.Sharing) string {
	t.Helper()
	code, err := s.GetInteractCode(owner, &s.Members[1], 1)
	require.NoError(t, err)
	return code
}

func recipientPreviewCode(t *testing.T, owner *instance.Instance, s *sharing.Sharing) string {
	t.Helper()
	perms, err := s.CreatePreviewPermissions(owner)
	require.NoError(t, err)
	return perms.Codes[s.Members[1].Email]
}

func newTokenContext(inst *instance.Instance, token string) echo.Context {
	req := httptest.NewRequest("GET", "/", nil)
	if token != "" {
		req.Header.Set(echo.HeaderAuthorization, "Bearer "+token)
	}
	c := echo.New().NewContext(req, httptest.NewRecorder())
	c.Set("instance", inst)
	return c
}

func TestActorShareInteract(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	alice := testutils.NewSetup(t, t.Name()+"-alice").GetTestInstance()
	bob := testutils.NewSetup(t, t.Name()+"-bob").GetTestInstance()

	const bobEmail = "bob@example.net"

	newCode := func(t *testing.T, status, memberInstance string) string {
		t.Helper()
		return recipientInteractCode(t, alice, newMemberSharing(t, alice, status, bobEmail, memberInstance))
	}

	resolve := func(t *testing.T, token string) (echo.Context, *Actor) {
		t.Helper()
		c := newTokenContext(alice, token)
		_, err := GetPermission(c)
		require.NoError(t, err)
		actor, ok := GetActor(c)
		require.True(t, ok)
		return c, actor
	}

	t.Run("AcceptedLocalMemberIsPerson", func(t *testing.T) {
		c, actor := resolve(t, newCode(t, sharing.MemberStatusReady, "https://"+bob.Domain))
		require.True(t, actor.Person)
		require.Equal(t, vfs.TrashedByKindMember, actor.Kind)
		require.Equal(t, bob.Domain, actor.Domain)
		require.NotNil(t, actor.Instance)
		require.Equal(t, bob.Domain, actor.Instance.Domain)
		origin, domain := RequestAttribution(c)
		require.Equal(t, ActorMember, origin)
		require.Equal(t, bob.Domain, domain)
	})

	t.Run("NotAcceptedMemberHasNoInstance", func(t *testing.T) {
		for _, status := range []string{
			sharing.MemberStatusMailNotSent,
			sharing.MemberStatusPendingInvitation,
			sharing.MemberStatusSeen,
		} {
			c, actor := resolve(t, newCode(t, status, "https://"+bob.Domain))
			require.True(t, actor.Person, status)
			require.Equal(t, bob.Domain, actor.Domain, status)
			require.Nil(t, actor.Instance, status)
			origin, domain := RequestAttribution(c)
			require.Equal(t, ActorUnknown, origin, status)
			require.Empty(t, domain, status)
		}
	})

	t.Run("AcceptedRemoteMemberHasNoInstance", func(t *testing.T) {
		c, actor := resolve(t, newCode(t, sharing.MemberStatusReady, "https://ghost.example.net"))
		require.True(t, actor.Person)
		require.Equal(t, "ghost.example.net", actor.Domain)
		require.Nil(t, actor.Instance)
		origin, domain := RequestAttribution(c)
		require.Equal(t, ActorMember, origin)
		require.Equal(t, "ghost.example.net", domain)
	})

	t.Run("RevokedMemberIsRefused", func(t *testing.T) {
		c := newTokenContext(alice, newCode(t, sharing.MemberStatusRevoked, "https://"+bob.Domain))
		_, err := GetPermission(c)
		require.ErrorIs(t, err, permission.ErrInvalidToken)
		_, ok := GetActor(c)
		require.False(t, ok)
	})

	t.Run("ActorAlreadySetIsKept", func(t *testing.T) {
		c := newTokenContext(alice, newCode(t, sharing.MemberStatusReady, "https://"+bob.Domain))
		pinned := anonymousShareActor()
		SetActor(c, pinned)
		_, err := GetPermission(c)
		require.NoError(t, err)
		actor, ok := GetActor(c)
		require.True(t, ok)
		require.Same(t, pinned, actor)
	})

	t.Run("NoTokenHasNoActor", func(t *testing.T) {
		c := newTokenContext(alice, "")
		require.NoError(t, ResolveRequestActor(c, alice, &permission.Permission{
			Type: permission.TypeShareInteract,
		}))
		_, ok := GetActor(c)
		require.False(t, ok)
	})
}

func TestDriveCodeAttribution(t *testing.T) {
	const drive, file = "/sharings/drives/drive-id/file-id", "/files/file-id"
	ready := &sharing.Member{Status: sharing.MemberStatusReady, PublicName: "Bob", Instance: "https://bob.example.net"}
	pending := &sharing.Member{Status: sharing.MemberStatusPendingInvitation, PublicName: "Bob", Instance: "https://bob.example.net"}
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)

	for _, tc := range []struct {
		name, path, header string
		member             *sharing.Member
		want               ActorOrigin
	}{
		{"the member", drive, "owner", ready, ActorMember},
		{"somebody else with a code of the member's instance", drive, "member", ready, ActorUnknown},
		{"a link of the member", drive, "link", ready, ActorLink},
		{"a service of the member", drive, "non-person", ready, ActorNonPerson},
		{"nobody known", drive, "", ready, ActorUnknown},
		{"a value of a newer stack", drive, "robot", ready, ActorUnknown},
		{"a member who has not accepted", drive, "owner", pending, ActorUnknown},
		{"the code given to open a file", file, "", ready, ActorMember},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := echo.New().NewContext(httptest.NewRequest("PUT", tc.path, nil), httptest.NewRecorder())
			if tc.header != "" {
				c.Request().Header.Set(DriveActorHeader, tc.header)
			}
			inst := &instance.Instance{Domain: "alice.example.net"}
			SetInstance(c, inst)
			c.Set(contextShareCodeMember, sharing.CodeMember{Member: tc.member, Drive: true})
			require.NoError(t, ResolveRequestActor(c, inst, &permission.Permission{Type: permission.TypeShareInteract}))

			origin, _ := RequestAttribution(c)
			require.Equal(t, tc.want, origin)
			// The recents and the trash read the actor: it does not change.
			actor, ok := GetActor(c)
			require.True(t, ok)
			require.True(t, actor.Person)
			require.Equal(t, "Bob", actor.DisplayName())
		})
	}
}

// TestActorMemberOfCurrentToken swaps the token of a request the way the shared
// drive proxy does: the member of the former token, found on another instance,
// must not be credited for what follows.
func TestActorMemberOfCurrentToken(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	alice := testutils.NewSetup(t, t.Name()+"-alice").GetTestInstance()
	bob := testutils.NewSetup(t, t.Name()+"-bob").GetTestInstance()

	// Bob is the recipient of a sharing of Alice, and Alice of a sharing of Bob.
	bobOnAlice := newMemberSharing(t, alice, sharing.MemberStatusReady, "bob@example.net", "https://"+bob.Domain)
	aliceOnBob := newMemberSharing(t, bob, sharing.MemberStatusReady, "alice@example.net", "https://"+alice.Domain)
	driveCode := recipientInteractCode(t, bob, aliceOnBob)

	swapToken := func(c echo.Context, token string) {
		c.Request().Header.Set(echo.HeaderAuthorization, "Bearer "+token)
		ForcePermission(c, nil)
		c.Set("claims", nil)
		SetInstance(c, bob)
	}

	// requireNoKeptMember checks the member left in the context, by resolving
	// an actor from it.
	requireNoKeptMember := func(t *testing.T, c echo.Context) {
		t.Helper()
		SetActor(c, nil)
		require.NoError(t, ResolveRequestActor(c, bob, &permission.Permission{
			Type: permission.TypeShareInteract,
		}))
		_, ok := GetActor(c)
		require.False(t, ok)

		require.NoError(t, ResolveRequestActor(c, bob, &permission.Permission{
			Type: permission.TypeSharePreview,
		}))
		actor, ok := GetActor(c)
		require.True(t, ok)
		require.Equal(t, vfs.TrashedByKindAnonymousShare, actor.Kind)
	}

	for name, formerCode := range map[string]string{
		"Interact": recipientInteractCode(t, alice, bobOnAlice),
		"Preview":  recipientPreviewCode(t, alice, bobOnAlice),
	} {
		newSwappedContext := func(t *testing.T) echo.Context {
			t.Helper()
			c := newTokenContext(alice, formerCode)
			_, err := GetPermission(c)
			require.NoError(t, err)
			actor, ok := GetActor(c)
			require.True(t, ok)
			require.Equal(t, bob.Domain, actor.Domain)
			return c
		}

		t.Run(name+"/DriveTokenGivesItsMember", func(t *testing.T) {
			c := newSwappedContext(t)
			swapToken(c, driveCode)
			SetActor(c, nil)

			_, err := GetPermission(c)
			require.NoError(t, err)
			actor, ok := GetActor(c)
			require.True(t, ok)
			require.Equal(t, alice.Domain, actor.Domain)
			require.NotNil(t, actor.Instance)
			require.Equal(t, alice.Domain, actor.Instance.Domain)
		})

		t.Run(name+"/ActorOfFormerTokenIsKept", func(t *testing.T) {
			c := newSwappedContext(t)
			swapToken(c, driveCode)

			_, err := GetPermission(c)
			require.NoError(t, err)
			actor, ok := GetActor(c)
			require.True(t, ok)
			require.Equal(t, bob.Domain, actor.Domain)
		})

		t.Run(name+"/InvalidTokenForgetsTheMember", func(t *testing.T) {
			c := newSwappedContext(t)
			swapToken(c, "not-a-token")
			_, err := GetPermission(c)
			require.Error(t, err)
			requireNoKeptMember(t, c)
		})

		t.Run(name+"/UnknownShortcodeForgetsTheMember", func(t *testing.T) {
			c := newSwappedContext(t)
			swapToken(c, "abcdefghijkl")
			_, err := GetPermission(c)
			require.Error(t, err)
			requireNoKeptMember(t, c)
		})

		t.Run(name+"/OtherKindOfTokenForgetsTheMember", func(t *testing.T) {
			token, err := bob.MakeJWT(consts.CLIAudience, "cli", consts.Files, "", time.Now())
			require.NoError(t, err)

			c := newSwappedContext(t)
			swapToken(c, token)
			_, err = GetPermission(c)
			require.NoError(t, err)
			requireNoKeptMember(t, c)
		})
	}
}

func TestActorPersonAndInstance(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	alice := testutils.NewSetup(t, t.Name()+"-alice").GetTestInstance()
	bob := testutils.NewSetup(t, t.Name()+"-bob").GetTestInstance()

	resolve := func(t *testing.T, pdoc *permission.Permission, claims *permission.Claims) *Actor {
		t.Helper()
		e := echo.New()
		c := e.NewContext(httptest.NewRequest("GET", "/", nil), httptest.NewRecorder())
		if claims != nil {
			c.Set("claims", *claims)
		}
		require.NoError(t, ResolveRequestActor(c, alice, pdoc))
		actor, ok := GetActor(c)
		require.True(t, ok)
		require.Equal(t, alice.Domain, actor.Domain)
		require.Same(t, alice, actor.Instance)
		return actor
	}

	t.Run("SessionAppTokenIsPerson", func(t *testing.T) {
		actor := resolve(t, &permission.Permission{Type: permission.TypeWebapp},
			&permission.Claims{SessionID: "session-id"})
		require.True(t, actor.Person)
	})

	t.Run("AppTokenWithoutSessionIsNotPerson", func(t *testing.T) {
		actor := resolve(t, &permission.Permission{Type: permission.TypeWebapp},
			&permission.Claims{})
		require.False(t, actor.Person)
	})

	t.Run("KonnectorIsNotPerson", func(t *testing.T) {
		actor := resolve(t, &permission.Permission{Type: permission.TypeKonnector}, nil)
		require.False(t, actor.Person)
	})

	t.Run("CLIIsNotPerson", func(t *testing.T) {
		actor := resolve(t, &permission.Permission{Type: permission.TypeCLI}, nil)
		require.False(t, actor.Person)
	})

	t.Run("FlagshipClientIsPerson", func(t *testing.T) {
		actor := resolve(t, &permission.Permission{
			Type:   permission.TypeOauth,
			Client: &oauth.Client{Flagship: true},
		}, &permission.Claims{Scope: "io.cozy.files"})
		require.True(t, actor.Person)
	})

	t.Run("DesktopClientIsPerson", func(t *testing.T) {
		actor := resolve(t, &permission.Permission{
			Type:   permission.TypeOauth,
			Client: &oauth.Client{ClientKind: "desktop"},
		}, &permission.Claims{Scope: "io.cozy.files"})
		require.True(t, actor.Person)
	})

	t.Run("WholeScopeOAuthTokenIsPerson", func(t *testing.T) {
		actor := resolve(t, &permission.Permission{
			Type:   permission.TypeOauth,
			Client: &oauth.Client{ClientKind: "mobile"},
		}, &permission.Claims{Scope: "*"})
		require.True(t, actor.Person)
	})

	t.Run("OtherOAuthClientIsNotPerson", func(t *testing.T) {
		actor := resolve(t, &permission.Permission{
			Type:   permission.TypeOauth,
			Client: &oauth.Client{ClientKind: "mobile"},
		}, &permission.Claims{Scope: "io.cozy.files"})
		require.False(t, actor.Person)
	})

	t.Run("ReadyLocalMemberHasInstance", func(t *testing.T) {
		actor := actorFromMember(alice, &sharing.Member{
			Status:   sharing.MemberStatusReady,
			Instance: "https://" + bob.Domain,
		})
		require.True(t, actor.Person)
		require.Equal(t, bob.Domain, actor.Domain)
		require.NotNil(t, actor.Instance)
		require.Equal(t, bob.Domain, actor.Instance.Domain)
	})

	t.Run("NotReadyLocalMemberHasNoInstance", func(t *testing.T) {
		for _, status := range []string{
			sharing.MemberStatusMailNotSent,
			sharing.MemberStatusPendingInvitation,
			sharing.MemberStatusSeen,
		} {
			actor := actorFromMember(alice, &sharing.Member{
				Status:   status,
				Instance: "https://" + bob.Domain,
			})
			require.True(t, actor.Person, status)
			require.Equal(t, bob.Domain, actor.Domain, status)
			require.Nil(t, actor.Instance, status)
		}
	})

	t.Run("RemoteMemberHasNoInstance", func(t *testing.T) {
		actor := actorFromMember(alice, &sharing.Member{
			Status:   sharing.MemberStatusReady,
			Instance: "https://ghost.example.net",
		})
		require.True(t, actor.Person)
		require.Equal(t, "ghost.example.net", actor.Domain)
		require.Nil(t, actor.Instance)
		require.Nil(t, memberInstance(alice, "ghost.example.net"))
	})
}

func TestActorNameIsReadWhenAsked(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}

	config.UseTestFile(t)
	named := testutils.NewSetup(t, t.Name()+"-named").GetTestInstance(&lifecycle.Options{PublicName: "Alice"})
	unnamed := testutils.NewSetup(t, t.Name()+"-unnamed").GetTestInstance()

	for inst, want := range map[*instance.Instance]string{named: "Alice", unnamed: unnamed.Domain} {
		c := echo.New().NewContext(httptest.NewRequest("GET", "/", nil), httptest.NewRecorder())
		require.NoError(t, ResolveRequestActor(c, inst, &permission.Permission{Type: permission.TypeCLI}))
		actor, ok := GetActor(c)
		require.True(t, ok)
		require.Empty(t, actor.displayName, "no settings read to resolve the actor")
		require.Equal(t, want, actor.DisplayName())
		require.Nil(t, actor.unreadNameOf, "the name is kept")
		require.Equal(t, want, actor.DisplayName())
	}
}
