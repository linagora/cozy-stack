package sharing

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/client/request"
	"github.com/cozy/cozy-stack/model/contact"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/job"
	"github.com/cozy/cozy-stack/model/orgdirectory"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/jsonapi"
	multierror "github.com/hashicorp/go-multierror"
	"github.com/labstack/echo/v4"
)

// Group contains the information about a group of members of the sharing.
type Group struct {
	ID       string `json:"id,omitempty"`
	Name     string `json:"name"`
	Color    string `json:"color,omitempty"`
	AddedBy  int    `json:"addedBy"` // The index of the member who added the group
	ReadOnly bool   `json:"read_only"`
	Revoked  bool   `json:"revoked,omitempty"`
}

// AddGroup adds a group of contacts identified by its ID to the members of the
// sharing.
func (s *Sharing) AddGroup(inst *instance.Instance, groupID string, readOnly bool) error {
	for _, g := range s.Groups {
		if g.ID == groupID && !g.Revoked {
			return ErrGroupCannotBeAddedTwice
		}
	}

	group, members, err := groupMembers(inst, groupID, readOnly)
	if err != nil {
		return err
	}

	groupIndex := len(s.Groups)
	for _, m := range members {
		m.Groups = []int{groupIndex}
		m.OnlyInGroups = true
		_, idx, err := s.addMember(inst, m)
		if err != nil {
			return err
		}
		addGroupToMember(&s.Members[idx], groupIndex)
	}

	g := Group{
		ID:       groupID,
		Name:     group.Name(),
		Color:    group.Color(),
		AddedBy:  0,
		ReadOnly: readOnly,
	}
	s.Groups = append(s.Groups, g)
	return nil
}

// groupMembers finds the group and turns its contacts into members. The user
// of inst is left out, since they are in the groups of the org instance.
func groupMembers(inst *instance.Instance, groupID string, readOnly bool) (*contact.Group, []Member, error) {
	group, db, err := findGroup(inst, groupID)
	if err != nil {
		return nil, nil, err
	}
	contacts, err := group.GetAllContacts(db)
	if err != nil {
		return nil, nil, err
	}
	selfURL := inst.PageURL("", nil)
	selfEmail, _ := inst.SettingsEMail()
	var members []Member
	for _, c := range contacts {
		m := buildMemberFromContact(c, readOnly)
		if m.Instance == selfURL || (m.Email != "" && strings.EqualFold(m.Email, selfEmail)) {
			continue
		}
		members = append(members, m)
	}
	return group, members, nil
}

// findGroup resolves B2B groups on the org instance even while replication is
// retained. Only replicated directories may fall back to a local group copy.
// A member may not see the other groups of the org instance.
func findGroup(inst *instance.Instance, groupID string) (*contact.Group, *instance.Instance, error) {
	if orgdirectory.IsManagedDirectoryGroupID(groupID) {
		orgInst, err := findOrgInstance(inst)
		if err != nil {
			return nil, nil, err
		}
		if orgInst != nil {
			group, err := contact.FindGroup(orgInst, groupID)
			if err == nil && orgdirectory.IsManagedDirectoryDoc(&group.JSONDoc) {
				return group, orgInst, nil
			}
			if err != nil && !couchdb.IsNotFoundError(err) && !couchdb.IsNoDatabaseError(err) {
				return nil, nil, err
			}
		}
		if inst.HasCentralizedOrgDirectory() {
			return nil, nil, &couchdb.Error{StatusCode: http.StatusNotFound, Name: "not_found", Reason: "missing organization group"}
		}
	}
	group, err := contact.FindGroup(inst, groupID)
	return group, inst, err
}

// RevokeGroup revokes a group of members on the sharer Cozy. After that, the
// sharing is disabled if there are no longer any active recipient. Revoking
// an already revoked group is a no-op. It returns ErrInvalidGroupIndex if the
// index does not refer to a group of the sharing.
func (s *Sharing) RevokeGroup(inst *instance.Instance, index int) error {
	if !s.Owner {
		return ErrInvalidSharing
	}
	if index < 0 || index >= len(s.Groups) {
		return ErrInvalidGroupIndex
	}
	if s.Groups[index].Revoked {
		return nil
	}

	var errs []error
	for i, m := range s.Members {
		inGroup := false
		for _, idx := range m.Groups {
			if idx == index {
				inGroup = true
			}
		}
		if !inGroup {
			continue
		}
		removeGroupFromMember(&s.Members[i], index)
		if m.OnlyInGroups && len(s.Members[i].Groups) == 0 {
			s.Members[i].Groups = m.Groups
			if err := s.revokeRecipientAfterRemovingGroup(inst, i, index); err != nil {
				errs = append(errs, err)
			}
		}
	}
	// Keep the group active, so that a retry revokes the members that failed.
	if len(errs) > 0 {
		return errors.Join(append(errs, couchdb.UpdateDoc(inst, s))...)
	}

	s.Groups[index].Revoked = true
	if s.Drive {
		return s.NoMoreRecipient(inst)
	}
	return couchdb.UpdateDoc(inst, s)
}

// UpdateGroups is called when a contact is added or removed to a group. It
// finds the sharings for this group, and adds or removes the member to those
// sharings.
func UpdateGroups(inst *instance.Instance, msg job.ShareGroupMessage) error {
	// Centralized managed groups are reconciled by explicit, retryable jobs.
	centralized := inst.HasCentralizedOrgDirectory()
	if msg.RenamedGroup != nil {
		if centralized && orgdirectory.IsManagedDirectoryGroupID(msg.RenamedGroup.ID()) {
			return nil
		}
		return updateGroupMetadata(inst, msg.RenamedGroup)
	}
	if msg.DeletedGroupID != "" {
		if centralized && orgdirectory.IsManagedDirectoryGroupID(msg.DeletedGroupID) {
			return nil
		}
		return revokeDeletedGroup(inst, msg.DeletedGroupID)
	}
	if centralized {
		msg.GroupsAdded = slices.DeleteFunc(slices.Clone(msg.GroupsAdded), orgdirectory.IsManagedDirectoryGroupID)
		msg.GroupsRemoved = slices.DeleteFunc(slices.Clone(msg.GroupsRemoved), orgdirectory.IsManagedDirectoryGroupID)
		if len(msg.GroupsAdded) == 0 && len(msg.GroupsRemoved) == 0 && !msg.BecomeInvitable {
			return nil
		}
	}

	var c *contact.Contact
	if msg.DeletedDoc != nil {
		c = &contact.Contact{JSONDoc: *msg.DeletedDoc}
	} else {
		doc, err := contact.Find(inst, msg.ContactID)
		if err != nil {
			return err
		}
		c = doc
	}

	sharings, err := FindActive(inst)
	if err != nil {
		return err
	}

	var errm error
	for _, s := range sharings {
		for _, added := range msg.GroupsAdded {
			for idx, group := range s.Groups {
				// The job can run after the group was revoked from the sharing
				if group.ID == added && !group.Revoked {
					if s.Owner {
						if err := s.AddMemberToGroup(inst, idx, c); err != nil {
							errm = multierror.Append(errm, err)
						}
					} else {
						if err := s.DelegateAddMemberToGroup(inst, idx, c); err != nil {
							errm = multierror.Append(errm, err)
						}
					}
				}
			}
		}
		for _, removed := range msg.GroupsRemoved {
			for idx, group := range s.Groups {
				if group.ID == removed {
					if s.Owner {
						if err := s.RemoveMemberFromGroup(inst, idx, c); err != nil {
							errm = multierror.Append(errm, err)
						}
					} else {
						if err := s.DelegateRemoveMemberFromGroup(inst, idx, c); err != nil {
							errm = multierror.Append(errm, err)
						}
					}
				}
			}
		}

		if msg.BecomeInvitable {
			if err := s.AddInvitationForContact(inst, c); err != nil {
				errm = multierror.Append(errm, err)
			}
		}
	}

	return errm
}

func revokeDeletedGroup(inst *instance.Instance, groupID string) error {
	sharings, err := FindActive(inst)
	if err != nil {
		return err
	}

	var errm error
	for _, s := range sharings {
		for idx, group := range s.Groups {
			if group.ID != groupID || group.Revoked {
				continue
			}
			if s.Owner {
				if err := s.RevokeGroup(inst, idx); err != nil {
					errm = multierror.Append(errm, err)
				}
			} else if s.OrgDrive && orgdirectory.IsManagedDirectoryGroupID(groupID) {
				// SyncGroupDeleted deletes an org group on every instance of
				// the organization, including the owner of an org drive: the
				// owner gets the same delete event and revokes the group
				// itself. Delegating here would revoke it twice.
				continue
			} else if err := s.DelegateRevokeGroup(inst, idx); err != nil {
				errm = multierror.Append(errm, err)
			} else {
				// Mark the group revoked locally so a retry of the share-group
				// job does not delegate the same revocation again.
				s.Groups[idx].Revoked = true
				if err := couchdb.UpdateDoc(inst, s); err != nil {
					errm = multierror.Append(errm, err)
				}
			}
		}
	}
	return errm
}

func updateGroupMetadata(inst *instance.Instance, doc *couchdb.JSONDoc) error {
	sharings, err := FindActive(inst)
	if err != nil {
		return err
	}

	updatedGroup := &contact.Group{JSONDoc: *doc}
	var errm error
	for _, s := range sharings {
		for idx, group := range s.Groups {
			if group.ID == doc.ID() {
				if name, ok := doc.M["name"].(string); ok {
					group.Name = name
				}
				group.Color = updatedGroup.Color()
				s.Groups[idx] = group
				if err := couchdb.UpdateDoc(inst, s); err != nil {
					errm = multierror.Append(errm, err)
				}
				cloned := s.Clone().(*Sharing)
				go cloned.NotifyRecipients(inst, nil)
			}
		}
	}

	return errm
}

// AddMemberToGroup adds a contact to a sharing via a group (on the owner).
func (s *Sharing) AddMemberToGroup(inst *instance.Instance, groupIndex int, contact *contact.Contact) error {
	if i := s.groupMemberIndex(groupIndex, contact); i < 0 {
		if err := s.addGroupMember(inst, groupIndex, contact); err != nil {
			return err
		}
		if err := couchdb.UpdateDoc(inst, s); err != nil {
			return err
		}
	} else if s.Members[i].Status != MemberStatusMailNotSent {
		return nil
	}
	if err := s.inviteMembers(inst); err != nil {
		return err
	}
	cloned := s.Clone().(*Sharing)
	go cloned.NotifyRecipients(inst, nil)
	return nil
}

// addGroupMember adds a contact to a group in memory, without saving or inviting it.
func (s *Sharing) addGroupMember(inst *instance.Instance, groupIndex int, contact *contact.Contact) error {
	m := buildMemberFromContact(contact, s.Groups[groupIndex].ReadOnly)
	m.OnlyInGroups = true
	_, idx, err := s.addMember(inst, m)
	if err != nil {
		return err
	}
	addGroupToMember(&s.Members[idx], groupIndex)
	return nil
}

// inviteMembers sends the invitations that were not sent yet.
func (s *Sharing) inviteMembers(inst *instance.Instance) error {
	var perms *permission.Permission
	if s.PreviewPath != "" {
		var err error
		if perms, err = s.CreatePreviewPermissions(inst); err != nil {
			return err
		}
	}
	return s.SendInvitations(inst, perms)
}

// DelegateAddMemberToGroup adds a contact to a sharing via a group (on a recipient).
func (s *Sharing) DelegateAddMemberToGroup(inst *instance.Instance, groupIndex int, contact *contact.Contact) error {
	if s.groupMemberIndex(groupIndex, contact) >= 0 {
		return nil
	}
	readOnly := s.Groups[groupIndex].ReadOnly
	m := buildMemberFromContact(contact, readOnly)
	m.OnlyInGroups = true
	m.Groups = []int{groupIndex}
	api := &APIDelegateAddContacts{
		sid:     s.ID(),
		members: []Member{m},
	}
	return s.SendDelegated(inst, api)
}

func addGroupToMember(member *Member, groupIndex int) bool {
	for _, index := range member.Groups {
		if index == groupIndex {
			return false
		}
	}
	member.Groups = append(member.Groups, groupIndex)
	sort.Ints(member.Groups)
	return true
}

func removeGroupFromMember(member *Member, groupIndex int) {
	var groups []int
	for _, index := range member.Groups {
		if index != groupIndex {
			groups = append(groups, index)
		}
	}
	member.Groups = groups
}

// groupMemberIndex returns the index of the group member matching the contact, or -1.
func (s *Sharing) groupMemberIndex(groupIndex int, c *contact.Contact) int {
	m := buildMemberFromContact(c, false)
	return s.groupPeople(groupIndex).find(m.Email, m.Instance)
}

// groupPeople indexes the recipients in a group, revoked ones included: they
// left or were removed on purpose, so they must not be invited again.
// shortcut: a member put back in the group before a failed cleanup is retried
// also stays out; mark explicit revocations if that shows up.
func (s *Sharing) groupPeople(groupIndex int) people {
	p := newPeople()
	for i, m := range s.Members {
		if i > 0 && slices.Contains(m.Groups, groupIndex) {
			p.add(m.Email, m.Instance, i)
		}
	}
	return p
}

// people finds a person by case-insensitive email, or else by Cozy URL.
type people struct{ emails, instances map[string]int }

func newPeople() people {
	return people{emails: map[string]int{}, instances: map[string]int{}}
}

func (p people) add(email, cozyURL string, index int) {
	if email != "" {
		p.emails[strings.ToLower(email)] = index
	}
	if cozyURL != "" {
		p.instances[cozyURL] = index
	}
}

// find returns the index given to add for this person, or -1.
func (p people) find(email, cozyURL string) int {
	if i, ok := p.emails[strings.ToLower(email)]; ok {
		return i
	}
	if i, ok := p.instances[cozyURL]; ok {
		return i
	}
	return -1
}

// RemoveMemberFromGroup removes a member of a group.
func (s *Sharing) RemoveMemberFromGroup(inst *instance.Instance, groupIndex int, contact *contact.Contact) error {
	var email string
	if addr, err := contact.ToMailAddress(); err == nil {
		email = addr.Email
	}
	cozyURL := contact.PrimaryCozyURL()

	matchMember := func(m Member) bool {
		if m.Email != "" && m.Email == email {
			return true
		}
		if m.Instance != "" && m.Instance == cozyURL {
			return true
		}
		return false
	}

	for i, m := range s.Members {
		if !matchMember(m) {
			continue
		}

		removeGroupFromMember(&s.Members[i], groupIndex)

		if m.OnlyInGroups && len(s.Members[i].Groups) == 0 {
			s.Members[i].Groups = m.Groups
			return s.revokeRecipientAfterRemovingGroup(inst, i, groupIndex)
		} else {
			return couchdb.UpdateDoc(inst, s)
		}
	}

	return nil
}

// DelegateRemoveMemberFromGroup removes a member from a sharing group (on a recipient).
func (s *Sharing) DelegateRemoveMemberFromGroup(inst *instance.Instance, groupIndex int, contact *contact.Contact) error {
	var email string
	if addr, err := contact.ToMailAddress(); err == nil {
		email = addr.Email
	}
	cozyURL := contact.PrimaryCozyURL()

	for i, m := range s.Members {
		if (m.Email != "" && m.Email == email) || (m.Instance != "" && m.Instance == cozyURL) {
			return s.sendDelegationRequest(inst, http.MethodDelete, fmt.Sprintf("/sharings/%s/groups/%d/%d", s.SID, groupIndex, i))
		}
	}
	return ErrMemberNotFound
}

// DelegateRevokeGroup is used by a recipient to ask the sharer to revoke a
// whole group of members of the sharing.
func (s *Sharing) DelegateRevokeGroup(inst *instance.Instance, groupIndex int) error {
	return s.sendDelegationRequest(inst, http.MethodDelete, fmt.Sprintf("/sharings/%s/groups/%d", s.SID, groupIndex))
}

// sendDelegationRequest sends a request to the sharing owner to take action on
// behalf of the requesting member.
func (s *Sharing) sendDelegationRequest(inst *instance.Instance, verb, path string) error {
	u, err := url.Parse(s.Members[0].Instance)
	if err != nil {
		return err
	}
	if len(s.Credentials) == 0 {
		return ErrInvalidSharing
	}
	c := &s.Credentials[0]
	if c.AccessToken == nil {
		return ErrInvalidSharing
	}
	opts := &request.Options{
		Method: verb,
		Scheme: u.Scheme,
		Domain: u.Host,
		Path:   path,
		Headers: request.Headers{
			echo.HeaderAuthorization: "Bearer " + c.AccessToken.AccessToken,
		},
		ParseError: ParseRequestError,
	}
	res, err := request.Req(opts)
	if res != nil && ShouldRefreshToken(res.StatusCode) {
		res, err = RefreshToken(inst, res, err, s, &s.Members[0], c, opts, nil)
	}
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		return ErrInternalServerError
	}
	return nil
}

func (s *Sharing) DelegatedRemoveMemberFromGroup(inst *instance.Instance, groupIndex, memberIndex int) error {
	groups := s.Members[memberIndex].Groups
	removeGroupFromMember(&s.Members[memberIndex], groupIndex)

	if s.Members[memberIndex].OnlyInGroups && len(s.Members[memberIndex].Groups) == 0 {
		s.Members[memberIndex].Groups = groups
		return s.revokeRecipientAfterRemovingGroup(inst, memberIndex, groupIndex)
	} else {
		return couchdb.UpdateDoc(inst, s)
	}
}

func (s *Sharing) AddInvitationForContact(inst *instance.Instance, contact *contact.Contact) error {
	var email string
	if addr, err := contact.ToMailAddress(); err == nil {
		email = addr.Email
	}
	cozyURL := contact.PrimaryCozyURL()
	name := contact.PrimaryName()
	groupIDs := contact.GroupIDs()

	matchMember := func(m Member) bool {
		if m.Name != name {
			return false
		}
		for _, gid := range groupIDs {
			for _, g := range m.Groups {
				if s.Groups[g].ID == gid {
					return true
				}
			}
		}
		return false
	}

	for i, m := range s.Members {
		if i == 0 || m.Status != MemberStatusMailNotSent {
			continue
		}
		if !matchMember(m) {
			continue
		}
		m.Email = email
		m.Instance = cozyURL
		s.Members[i] = m

		if !s.Owner {
			return s.DelegateAddInvitation(inst, i)
		}

		// We can ignore the error as we will try again to save the sharing
		// after sending the invitation.
		_ = couchdb.UpdateDoc(inst, s)
		var perms *permission.Permission
		var err error
		if s.PreviewPath != "" {
			if perms, err = s.CreatePreviewPermissions(inst); err != nil {
				return err
			}
		}
		if err = s.SendInvitations(inst, perms); err != nil {
			return err
		}
		cloned := s.Clone().(*Sharing)
		go cloned.NotifyRecipients(inst, nil)
		return nil
	}

	return nil
}

func (s *Sharing) DelegateAddInvitation(inst *instance.Instance, memberIndex int) error {
	body, err := json.Marshal(map[string]interface{}{
		"data": map[string]interface{}{
			"type":       consts.SharingsMembers,
			"attributes": s.Members[memberIndex],
		},
	})
	if err != nil {
		return err
	}
	u, err := url.Parse(s.Members[0].Instance)
	if err != nil {
		return err
	}
	c := &s.Credentials[0]
	if c.AccessToken == nil {
		return ErrInvalidSharing
	}
	opts := &request.Options{
		Method: http.MethodPost,
		Scheme: u.Scheme,
		Domain: u.Host,
		Path:   fmt.Sprintf("/sharings/%s/members/%d/invitation", s.ID(), memberIndex),
		Headers: request.Headers{
			echo.HeaderAccept:        echo.MIMEApplicationJSON,
			echo.HeaderContentType:   jsonapi.ContentType,
			echo.HeaderAuthorization: "Bearer " + c.AccessToken.AccessToken,
		},
		Body:       bytes.NewReader(body),
		ParseError: ParseRequestError,
	}
	res, err := request.Req(opts)
	if res != nil && ShouldRefreshToken(res.StatusCode) {
		res, err = RefreshToken(inst, res, err, s, &s.Members[0], c, opts, body)
	}
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return ErrInternalServerError
	}
	var states map[string]string
	if err = json.NewDecoder(res.Body).Decode(&states); err != nil {
		return err
	}

	// We can have conflicts when updating the sharing document, so we are
	// retrying when it is the case.
	maxRetries := 3
	i := 0
	for {
		s.Members[i].Status = MemberStatusReady
		if err := couchdb.UpdateDoc(inst, s); err == nil {
			break
		}
		i++
		if i > maxRetries {
			return err
		}
		time.Sleep(1 * time.Second)
		s, err = FindSharing(inst, s.SID)
		if err != nil {
			return err
		}
	}
	return s.SendInvitationsToMembers(inst, []Member{s.Members[memberIndex]}, states)
}
