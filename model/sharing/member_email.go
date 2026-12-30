package sharing

import (
	"slices"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/couchdb"
)

// ChangeDriveMemberEmail gives the e-mail of the instance member to its ready
// entries in the drive sid that the instance inst owns. The side services
// move her row to the new e-mail in one update, traced before the save as a
// loss is: the former e-mail loses the access. Nothing changes when the
// entries already have it.
func ChangeDriveMemberEmail(inst *instance.Instance, sid string, member *instance.Instance, email string) error {
	// The lock of the answers of the members, which write the entries too.
	mu := (&Sharing{SID: sid}).ownerAnswersLock(inst)
	if err := mu.Lock(); err != nil {
		return err
	}
	defer mu.Unlock()
	s, err := FindSharing(inst, sid)
	if couchdb.IsNotFoundError(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !s.Owner || !s.Drive || !s.Active {
		return nil
	}
	after := &Sharing{Members: slices.Clone(s.Members)}
	changed := false
	for i := 1; i < len(after.Members); i++ {
		m := &after.Members[i]
		if m.isReadyMemberOf(member) && !strings.EqualFold(m.Email, email) {
			if err := s.giveCardsTheCozyURL(inst, *m); err != nil {
				return err
			}
			m.Email = email
			changed = true
		}
	}
	if !changed {
		return nil
	}
	if err := keepCodesOnTheirEntries(inst, s, after); err != nil {
		return err
	}
	var loss *driveMemberLoss
	if s.publishesMemberLosses() {
		loss = &driveMemberLoss{changes: pairEmailChange(driveMemberDiff(s.driveMemberRows(), after.driveMemberRows()), member), at: time.Now().UTC()}
		if WriteDriveMemberTrace != nil {
			for _, c := range loss.changes {
				if err := WriteDriveMemberTrace(inst, s, c.change, c.told, c.previous, loss.at); err != nil {
					return err
				}
			}
		}
	}
	s.Members = after.Members
	if err := couchdb.UpdateDoc(inst, s); err != nil {
		return err
	}
	s.tellDriveMemberLoss(inst, loss)
	// The copies of the drive on the instances of the members learn it too.
	s.NotifyRecipients(inst)
	return nil
}

// giveCardsTheCozyURL gives the Cozy URL of the entry m to the cards of its
// groups that have its e-mail and no Cozy URL, before the entry takes a new
// e-mail: a group finds its members by e-mail, or else by Cozy URL.
func (s *Sharing) giveCardsTheCozyURL(inst *instance.Instance, m Member) error {
	for _, index := range m.Groups {
		if index < 0 || index >= len(s.Groups) || s.Groups[index].Revoked {
			continue
		}
		group, db, err := findGroup(inst, s.Groups[index].ID)
		if couchdb.IsNotFoundError(err) {
			continue
		}
		if err != nil {
			return err
		}
		cards, err := group.GetAllContacts(db)
		if err != nil {
			return err
		}
		for _, c := range cards {
			card := buildMemberFromContact(c, false)
			if card.Instance == "" && strings.EqualFold(card.Email, m.Email) {
				if err := c.AddCozyURL(db, m.Instance); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// keepCodesOnTheirEntries files the codes of the drive, before its save, so
// that each still leads to its entry once the e-mails of after are saved. A
// share code whose key would lead to another entry goes under the index of
// its entry, which leads to it whatever its e-mail, in one write. The preview
// has no index keys, as it is built again from the e-mails: the code of an
// entry that changes takes the new e-mail when it is free, and goes
// otherwise.
func keepCodesOnTheirEntries(inst *instance.Instance, before, after *Sharing) error {
	if err := keepInteractCodesOnTheirEntries(inst, before, after); err != nil {
		return err
	}
	return movePreviewCodes(inst, before, after)
}

func keepInteractCodesOnTheirEntries(inst *instance.Instance, before, after *Sharing) error {
	return permission.UpdateShareInteractCodes(inst, before.SID, func(codes map[string]string) bool {
		changed := false
		for i := 1; i < len(before.Members); i++ {
			key := before.memberCodeKey(codes, &before.Members[i], i)
			if key == "" || after.memberOfCodeKey(key) == &after.Members[i] {
				continue
			}
			code := codes[key]
			for k, c := range codes {
				if c == code {
					delete(codes, k)
				}
			}
			codes[keyFromMemberIndex(i)] = code
			changed = true
		}
		return changed
	})
}

func movePreviewCodes(inst *instance.Instance, before, after *Sharing) error {
	preview, err := permission.GetForSharePreview(inst, before.SID)
	if couchdb.IsNotFoundError(err) {
		return nil
	}
	if err != nil {
		return err
	}
	changed := false
	for i := 1; i < len(before.Members); i++ {
		from, to := previewCodeKey(&before.Members[i], i), previewCodeKey(&after.Members[i], i)
		code, ok := preview.Codes[from]
		if from == to || !ok || slices.ContainsFunc(after.Members, func(m Member) bool { return m.Email == from }) {
			continue
		}
		if _, held := preview.Codes[to]; !held {
			preview.Codes[to] = code
			if short, ok := preview.ShortCodes[from]; ok {
				preview.ShortCodes[to] = short
			}
		}
		delete(preview.Codes, from)
		delete(preview.ShortCodes, from)
		changed = true
	}
	if !changed {
		return nil
	}
	return couchdb.UpdateDoc(inst, preview)
}

// pairEmailChange tells the row of the member that moves from her former
// e-mail to the new one as one update with the former e-mail, instead of a
// removal and an addition: her access stays. The other rows she leaves go.
// A former row without e-mail, of an entry invited by its address alone, is
// told as removed: an update would name no former e-mail.
func pairEmailChange(changes []driveMemberChange, member *instance.Instance) []driveMemberChange {
	of := func(c driveMemberChange) bool {
		host := c.told.InstanceHost()
		return host != "" && member.HasDomain(host)
	}
	added := slices.IndexFunc(changes, func(c driveMemberChange) bool { return c.change == MemberAdded && of(c) })
	removed := slices.IndexFunc(changes, func(c driveMemberChange) bool {
		return c.change == MemberRemoved && c.told.Email != "" && of(c)
	})
	if added < 0 || removed < 0 {
		return changes
	}
	changes[added] = driveMemberChange{change: MemberUpdated, told: changes[added].told, previous: changes[removed].told.Email}
	return slices.Delete(changes, removed, removed+1)
}

// ChangeDriveOwnerEmail gives the e-mail to the owner of the drive sid, and
// returns the drive, or nil for a drive the instance does not own.
func ChangeDriveOwnerEmail(inst *instance.Instance, sid, email string) (*Sharing, error) {
	mu := (&Sharing{SID: sid}).ownerAnswersLock(inst)
	if err := mu.Lock(); err != nil {
		return nil, err
	}
	defer mu.Unlock()
	s, err := FindSharing(inst, sid)
	if couchdb.IsNotFoundError(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !s.Owner || !s.Drive || !s.Active || len(s.Members) == 0 {
		return nil, nil
	}
	if strings.EqualFold(s.Members[0].Email, email) {
		return s, nil
	}
	s.Members[0].Email = email
	if err := couchdb.UpdateDoc(inst, s); err != nil {
		return nil, err
	}
	s.NotifyRecipients(inst)
	return s, nil
}
