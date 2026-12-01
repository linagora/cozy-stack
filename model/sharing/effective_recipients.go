package sharing

import (
	"fmt"
	"strings"
)

// RecipientSource describes one sharing scope through which a recipient has
// access to the target: which sharing, which root, and how the access can be
// managed from the target's share modal.
type RecipientSource struct {
	SharingID   string `json:"sharing_id"`
	RootID      string `json:"root_id"`
	RootName    string `json:"root_name"`
	Kind        string `json:"kind"` // "self" | "ancestor"
	MemberIndex int    `json:"member_index"`
	ReadOnly    bool   `json:"read_only"`
	Manageable  bool   `json:"manageable"`
}

// EffectiveRecipient is a deduplicated person who can access the target,
// either through the target's own share ("self") or inherited from a shared
// ancestor ("ancestor"). ReadOnly is merged across sources with read-write
// winning over read-only. CanEditHere is true when at least one source is
// the target's own share.
type EffectiveRecipient struct {
	Name        string            `json:"name"`
	Email       string            `json:"email"`
	Instance    string            `json:"instance"`
	Status      string            `json:"status"`
	ReadOnly    bool              `json:"read_only"`
	CanEditHere bool              `json:"can_edit_here"`
	Sources     []RecipientSource `json:"sources"`
}

// EffectiveRecipients returns the combined list of people who can access the
// given file or folder: the direct members of every active additive sharing
// scope applying to the target (its own share plus inherited ancestor
// shares). Revoked members are excluded. Recipients are deduplicated by
// instance, with an email fallback. It is a read-only view: no sharing
// document is mutated and no inherited member is copied anywhere.
func (r *AccessResolver) EffectiveRecipients(targetID string) ([]EffectiveRecipient, error) {
	sharings, rootBySharing, err := r.applicableSharings(targetID)
	if err != nil {
		return nil, err
	}
	return effectiveRecipients(targetID, sharings, rootBySharing, func(s *Sharing) *Member {
		return s.MemberFor(r.inst)
	}), nil
}

// EffectiveRecipientsForMember is EffectiveRecipients as seen by a member, on
// the instance of the owner. The sharings above the topmost root of the member
// are left out: a member of a nested drive learns nothing about the drive
// above. The list is empty for a member who has not accepted.
func (r *AccessResolver) EffectiveRecipientsForMember(targetID string, member *Member) ([]EffectiveRecipient, error) {
	sharings, rootBySharing, err := r.applicableSharings(targetID)
	if err != nil {
		return nil, err
	}
	visible := sharingsVisibleTo(sharings, rootBySharing, member)
	return effectiveRecipients(targetID, visible, rootBySharing, func(s *Sharing) *Member {
		return s.MemberMatching(member)
	}), nil
}

// sharingsVisibleTo keeps the sharings from the topmost root of the member
// down. The roots are all on the path of the target, so the shorter is above.
func sharingsVisibleTo(sharings []*Sharing, rootBySharing map[string]rootInfo, member *Member) []*Sharing {
	scopes := matchScopes(sharings, rootBySharing, func(s *Sharing) *Member {
		return s.MemberMatching(member)
	})
	if len(scopes) == 0 {
		return nil
	}
	top := len(scopes[0].RootPath)
	for _, sc := range scopes[1:] {
		top = min(top, len(sc.RootPath))
	}
	var visible []*Sharing
	for _, s := range sharings {
		if info, ok := rootBySharing[s.SID]; ok && len(info.RootPath) >= top {
			visible = append(visible, s)
		}
	}
	return visible
}

// effectiveRecipients merges the members of the sharings. The caller is found
// in each sharing with selfIn, to say what they can manage.
func effectiveRecipients(targetID string, sharings []*Sharing, rootBySharing map[string]rootInfo, selfIn func(*Sharing) *Member) []EffectiveRecipient {
	var recipients []EffectiveRecipient
	index := make(map[string]int)
	dropped := make(map[int]bool)
	for _, s := range sharings {
		info, ok := rootBySharing[s.SID]
		if !ok {
			continue
		}
		kind := "ancestor"
		if info.RootID == targetID {
			kind = "self"
		}
		self := selfIn(s)
		canManage := self != nil && !self.ReadOnly
		for i := range s.Members {
			m := &s.Members[i]
			if m.Status == MemberStatusRevoked {
				continue
			}
			candidate := EffectiveRecipient{
				Name:     m.PrimaryName(),
				Email:    m.Email,
				Instance: m.Instance,
				Status:   m.Status,
				ReadOnly: m.ReadOnly,
				Sources: []RecipientSource{{
					SharingID:   s.SID,
					RootID:      info.RootID,
					RootName:    info.RootName,
					Kind:        kind,
					MemberIndex: i,
					ReadOnly:    m.ReadOnly,
					// i != 0: RevokeRecipient rejects the owner entry (index 0),
					// so it must not be reported as manageable.
					Manageable: kind == "self" && canManage && i != 0,
				}},
			}
			candidate.CanEditHere = kind == "self"

			key, aliases := recipientKeys(s.SID, i, m)
			pos, ok := index[key]
			if !ok {
				// The canonical key may miss when an earlier sharing
				// only registered an alias for this person: fall back
				// to the aliases before creating a duplicate.
				for _, alias := range aliases {
					if p, found := index[alias]; found {
						pos, ok = p, true
						break
					}
				}
			}
			if ok {
				recipients[pos].absorb(&candidate)
				index[key] = pos
				for _, alias := range aliases {
					if q, found := index[alias]; found && q != pos {
						// The alias was registered by another recipient that
						// turns out to be the same person (e.g. known by
						// instance in one share, by email in another, and a
						// third share bridges the two): merge it instead of
						// leaving an orphaned duplicate behind.
						recipients[pos].absorb(&recipients[q])
						dropped[q] = true
						for k, v := range index {
							if v == q {
								index[k] = pos
							}
						}
					}
					index[alias] = pos
				}
				continue
			}
			pos = len(recipients)
			index[key] = pos
			for _, alias := range aliases {
				index[alias] = pos
			}
			recipients = append(recipients, candidate)
		}
	}
	if len(dropped) > 0 {
		kept := recipients[:0]
		for i := range recipients {
			if !dropped[i] {
				kept = append(kept, recipients[i])
			}
		}
		recipients = kept
	}
	return recipients
}

// absorb merges another occurrence of the same person into the recipient:
// read-write wins over read-only, the most advanced status is kept, missing
// identity fields are filled in, and sources are combined.
func (rc *EffectiveRecipient) absorb(other *EffectiveRecipient) {
	rc.ReadOnly = rc.ReadOnly && other.ReadOnly // read-write wins
	rc.CanEditHere = rc.CanEditHere || other.CanEditHere
	if statusRank(other.Status) > statusRank(rc.Status) {
		rc.Status = other.Status
	}
	if (rc.Name == "" || rc.Name == rc.Email) && other.Name != "" {
		// The current name is empty or just the email fallback:
		// prefer an actual name when another source has one.
		rc.Name = other.Name
	}
	if rc.Email == "" {
		rc.Email = other.Email
	}
	if rc.Instance == "" {
		rc.Instance = other.Instance
	}
	rc.Sources = append(rc.Sources, other.Sources...)
}

// recipientKeys builds the dedup keys for a member: the instance host when
// known plus the lowercased email, so a person invited by email in one share
// and known by instance in another is still merged. The first key is the
// canonical one (instance preferred over email). When neither is set, a
// per-member unique key prevents merging nameless pending members.
func recipientKeys(sharingID string, memberIndex int, m *Member) (string, []string) {
	var keys []string
	if host := m.InstanceHost(); host != "" {
		keys = append(keys, "instance:"+host)
	}
	if m.Email != "" {
		keys = append(keys, "email:"+strings.ToLower(m.Email))
	}
	if len(keys) == 0 {
		return fmt.Sprintf("member:%s:%d", sharingID, memberIndex), nil
	}
	return keys[0], keys[1:]
}
