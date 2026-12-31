package sharing

import (
	"testing"

	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/require"
)

// Two entries of one person share her e-mail: each gets a code of its own,
// that leads to it, and the removal of one leaves the other.
func TestTwoEntriesWithTheSameEmailKeepTheirOwnCodes(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()

	for name, order := range map[string][]int{"first entry first": {1, 2}, "second entry first": {2, 1}} {
		t.Run(name, func(t *testing.T) {
			s := createDriveSharingForGroupTest(t, inst, name)
			s.Members = append(s.Members,
				Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@example.com"},
				Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@example.com", ReadOnly: true},
			)
			s.Credentials = append(s.Credentials, Credentials{State: "a"}, Credentials{State: "b"})
			require.NoError(t, couchdb.UpdateDoc(inst, s))

			codes := map[int]string{}
			for _, i := range order {
				code, err := s.GetInteractCode(inst, &s.Members[i], i)
				require.NoError(t, err)
				codes[i] = code
			}
			require.NotEqual(t, codes[1], codes[2])
			for _, i := range order {
				again, err := s.GetInteractCode(inst, &s.Members[i], i)
				require.NoError(t, err)
				require.Equal(t, codes[i], again, "entry %d reads its code again", i)
				m, err := s.FindMemberByInteractCode(inst, codes[i])
				require.NoError(t, err)
				require.Same(t, &s.Members[i], m, "the code of entry %d", i)
				own, err := s.memberInteractCode(inst, &s.Members[i])
				require.NoError(t, err)
				require.Equal(t, codes[i], own, "the code delivered to entry %d", i)
			}

			gone, kept := order[0], order[1]
			require.NoError(t, s.RemoveInteractPermissionsForAMember(inst, &s.Members[gone], gone))
			m, err := s.FindMemberByInteractCode(inst, codes[kept])
			require.NoError(t, err)
			require.Same(t, &s.Members[kept], m, "the code of the entry kept")
			m, err = s.FindMemberByInteractCode(inst, codes[gone])
			if err == nil {
				require.NotSame(t, &s.Members[gone], m, "a removed code leads to its entry no more")
				require.NotSame(t, &s.Members[kept], m, "a removed code leads to no other entry")
			}
		})
	}
}

// The codes made in one go for two entries that share an e-mail are two, and
// each leads to its entry.
func TestTheCodesMadeInOneGoForTwoEntriesWithTheSameEmail(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	inst := testutils.NewSetup(t, t.Name()).GetTestInstance()
	s := createDriveSharingForGroupTest(t, inst, "In one go")
	s.Members = append(s.Members,
		Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@example.com"},
		Member{Status: MemberStatusReady, Instance: "https://bob.cozy.tools", Email: "bob@example.com", ReadOnly: true},
	)
	s.Credentials = append(s.Credentials, Credentials{State: "a"}, Credentials{State: "b"})
	require.NoError(t, couchdb.UpdateDoc(inst, s))

	_, err := s.createInteractCodes(inst, []int{1, 2})
	require.NoError(t, err)
	interact, err := permission.GetForShareInteract(inst, s.SID)
	require.NoError(t, err)
	require.Len(t, interact.Codes, 2)
	for _, i := range []int{1, 2} {
		code := s.interactCodeOf(interact.Codes, &s.Members[i], i)
		m, err := s.FindMemberByCode(interact, code)
		require.NoError(t, err)
		require.Same(t, &s.Members[i], m, "the code of entry %d", i)
	}
}
