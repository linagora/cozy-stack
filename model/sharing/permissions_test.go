package sharing

import (
	"testing"

	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMemberOfCode(t *testing.T) {
	// A doc that is not for the codes of a sharing is refused before any read
	_, err := MemberOfCode(nil, &permission.Permission{Type: permission.TypeShareByLink, SourceID: "io.cozy.sharings/id"}, "code")
	require.ErrorIs(t, err, ErrInvalidSharing)
	_, err = MemberOfCode(nil, &permission.Permission{Type: permission.TypeSharePreview, SourceID: "no-slash"}, "code")
	require.ErrorIs(t, err, ErrInvalidSharing)

	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	require.NoError(t, couchdb.ResetDB(inst, consts.Permissions))

	for _, typ := range []string{permission.TypeSharePreview, permission.TypeShareInteract} {
		t.Run(typ, func(t *testing.T) {
			s := &Sharing{
				Owner: true,
				Members: []Member{
					{Status: MemberStatusOwner, Email: "alice@example.test"},
					{Status: MemberStatusPendingInvitation, Email: "bob@example.test"},
					{Status: MemberStatusRevoked, Email: "charlie@example.test"},
				},
			}
			require.NoError(t, couchdb.CreateDoc(inst, s))
			pdoc := &permission.Permission{
				Type:     typ,
				SourceID: consts.Sharings + "/" + s.SID,
				Codes:    map[string]string{"bob@example.test": "bob-code", "charlie@example.test": "charlie-code"},
			}
			require.NoError(t, couchdb.CreateDoc(inst, pdoc))

			member, err := MemberOfCode(inst, pdoc, "bob-code")
			require.NoError(t, err)
			require.Equal(t, "bob@example.test", member.Member.Email)
			saved, err := FindSharing(inst, s.SID)
			require.NoError(t, err)
			require.Equal(t, MemberStatusSeen, saved.Members[1].Status)

			_, err = MemberOfCode(inst, pdoc, "charlie-code")
			require.ErrorIs(t, err, permission.ErrInvalidToken)
			_, err = MemberOfCode(inst, pdoc, "unknown-code")
			require.ErrorIs(t, err, ErrMemberNotFound)
		})
	}
}

func TestMemberInteractCode(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	require.NoError(t, couchdb.ResetDB(inst, consts.Permissions))

	s := &Sharing{SID: "interact-codes"}
	_, err := s.memberInteractCode(inst, &Member{Email: "bob@example.test"})
	require.Error(t, err, "no share-interact doc")

	require.NoError(t, couchdb.CreateDoc(inst, &permission.Permission{
		Type:     permission.TypeShareInteract,
		SourceID: consts.Sharings + "/" + s.SID,
		Codes: map[string]string{
			"https://bob.example.test":  "by-instance",
			"bob@example.test":          "by-email",
			"https://dave.example.test": "dave-by-instance",
		},
	}))
	for _, tc := range []struct {
		member Member
		code   string
	}{
		{Member{Instance: "https://bob.example.test", Email: "bob@example.test"}, "by-email"},
		{Member{Instance: "https://bob.moved.test", Email: "bob@example.test"}, "by-email"},
		{Member{Instance: "https://bob.example.test"}, "by-instance"},
		{Member{Instance: "https://dave.example.test", Email: "dave@example.test"}, "dave-by-instance"},
		{Member{Instance: "https://charlie.example.test", Email: "charlie@example.test"}, ""},
	} {
		got, err := s.memberInteractCode(inst, &tc.member)
		require.NoError(t, err)
		require.Equal(t, tc.code, got)
	}
}

func TestMembersWithTheSameURLKeepTheirOwnCodes(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()

	const url = "https://shared.example.test"
	s := createDriveSharingForGroupTest(t, inst, "Same URL")
	s.Members = append(s.Members,
		Member{Status: MemberStatusReady, Email: "yves@example.test", Instance: url},
		Member{Status: MemberStatusReady, Instance: url},
	)
	s.Credentials = append(s.Credentials, Credentials{State: "y"}, Credentials{State: "x"})
	require.NoError(t, couchdb.UpdateDoc(inst, s))
	y, x := &s.Members[1], &s.Members[2]

	// The URL-only member gets its code first.
	codeX, err := s.GetInteractCode(inst, x, 2)
	require.NoError(t, err)
	codeY, err := s.GetInteractCode(inst, y, 1)
	require.NoError(t, err)
	require.NotEqual(t, codeX, codeY)

	interact, err := permission.GetForShareInteract(inst, s.SID)
	require.NoError(t, err)
	found, err := s.FindMemberByCode(interact, codeX)
	require.NoError(t, err)
	assert.Same(t, x, found)
	token, err := s.memberInteractCode(inst, y)
	require.NoError(t, err)
	assert.Equal(t, codeY, token)

	require.NoError(t, s.RemoveInteractPermissionsForAMember(inst, y, 1))
	interact, err = permission.GetForShareInteract(inst, s.SID)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{url: codeX}, interact.Codes)
}
