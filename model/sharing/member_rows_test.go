package sharing

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// quadraticDriveMemberRows is the table as it was built before its indexes,
// entry by entry: the indexed build must give the same rows.
func quadraticDriveMemberRows(s *Sharing) []driveMemberRow {
	keys := make([]string, len(s.Members))
	persons := make([]string, len(s.Members))
	listed := make([]bool, len(s.Members))
	for i := range s.Members {
		m := &s.Members[i]
		keys[i], persons[i] = driveRowKey(m), DriveMemberKey(m)
		listed[i] = m.Status == MemberStatusReady && m.Instance != ""
	}
	var rows []driveMemberRow
	var links []int
	for i := range s.Members {
		x := &s.Members[i]
		key := keys[i]
		if !listed[i] || slices.ContainsFunc(rows, func(r driveMemberRow) bool { return r.key == key }) {
			continue
		}
		links = links[:0]
		for j := range s.Members {
			if keys[j] == key && listed[j] {
				links = append(links, j)
			}
		}
		from, fromScore := x, -1
		for j := range s.Members {
			o := &s.Members[j]
			if !listed[j] || !slices.ContainsFunc(links, func(l int) bool {
				return persons[j] == persons[l] || (o.Email != "" && strings.EqualFold(o.Email, s.Members[l].Email))
			}) {
				continue
			}
			score := 0
			if !o.ReadOnly {
				score += 2
			}
			if keys[j] == key {
				score++
			}
			if score > fromScore {
				from, fromScore = o, score
			}
		}
		told := *x
		told.Instance, told.ReadOnly = from.Instance, from.ReadOnly
		rows = append(rows, driveMemberRow{key: key, told: told})
	}
	return rows
}

// Few instances and e-mails, in both cases, so that the entries share them in
// every way: one person under several e-mails, one e-mail on several
// instances, entries without either.
func randomDriveMembers(r *rand.Rand, n int) []Member {
	statuses := []string{MemberStatusReady, MemberStatusReady, MemberStatusReady, MemberStatusRevoked, MemberStatusMailNotSent, MemberStatusPendingInvitation}
	members := []Member{{Status: MemberStatusOwner, Instance: "https://owner.example.net", Email: "owner@example.com"}}
	for range n {
		m := Member{Status: statuses[r.IntN(len(statuses))], ReadOnly: r.IntN(2) == 0}
		if r.IntN(5) > 0 {
			m.Instance = fmt.Sprintf("https://p%d.example.net", r.IntN(6))
		}
		if r.IntN(5) > 0 {
			m.Email = fmt.Sprintf("p%d@example.com", r.IntN(6))
			if r.IntN(3) == 0 {
				m.Email = strings.ToUpper(m.Email)
			}
		}
		members = append(members, m)
	}
	return members
}

// quadraticDriveMemberDiff is the diff as it was before its indexes, row by
// row: the indexed diff must give the same changes.
func quadraticDriveMemberDiff(before, after []driveMemberRow) []driveMemberChange {
	var changes []driveMemberChange
	for _, b := range before {
		if !slices.ContainsFunc(after, func(a driveMemberRow) bool { return a.key == b.key }) {
			told := b.told
			told.Status = MemberStatusRevoked
			changes = append(changes, driveMemberChange{change: MemberRemoved, told: told})
		}
	}
	for _, a := range after {
		i := slices.IndexFunc(before, func(b driveMemberRow) bool { return b.key == a.key })
		switch {
		case i < 0:
			changes = append(changes, driveMemberChange{change: MemberAdded, told: a.told})
		case before[i].told.ReadOnly != a.told.ReadOnly || DriveMemberKey(&Member{Instance: before[i].told.Instance}) != DriveMemberKey(&Member{Instance: a.told.Instance}):
			changes = append(changes, driveMemberChange{change: MemberUpdated, told: a.told})
		}
	}
	return changes
}

func TestTheChangesOfADriveAreTheSameAsBeforeTheirIndexes(t *testing.T) {
	r := rand.New(rand.NewPCG(5773, 2))
	for round := range 3000 {
		before := (&Sharing{Members: randomDriveMembers(r, 1+r.IntN(12))}).driveMemberRows()
		after := (&Sharing{Members: randomDriveMembers(r, 1+r.IntN(12))}).driveMemberRows()
		if round%3 == 0 {
			// Keys twice, with another right: a scan reads the first one.
			again := slices.Clone(before)
			for i := range again {
				again[i].told.ReadOnly = !again[i].told.ReadOnly
			}
			before = append(before, again...)
		}
		require.Equal(t, quadraticDriveMemberDiff(before, after), driveMemberDiff(before, after), "round %d", round)
	}
}

func TestTheRowsOfADriveAreTheSameAsBeforeTheirIndexes(t *testing.T) {
	r := rand.New(rand.NewPCG(5773, 1))
	for round := range 3000 {
		s := &Sharing{Members: randomDriveMembers(r, 1+r.IntN(12))}
		require.Equal(t, quadraticDriveMemberRows(s), s.driveMemberRows(), "round %d: %+v", round, s.Members)
	}
}
