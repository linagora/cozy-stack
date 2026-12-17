package sharing

import (
	"testing"

	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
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
			"https://bob.example.test": "by-instance",
			"bob@example.test":         "by-email",
		},
	}))
	for code, m := range map[string]*Member{
		"by-instance": {Instance: "https://bob.example.test", Email: "bob@example.test"},
		"by-email":    {Instance: "https://bob.moved.test", Email: "bob@example.test"},
		"":            {Instance: "https://charlie.example.test", Email: "charlie@example.test"},
	} {
		got, err := s.memberInteractCode(inst, m)
		require.NoError(t, err)
		require.Equal(t, code, got)
	}
}
