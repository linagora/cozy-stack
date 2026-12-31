package sharing

// The permission docs of a sharing are used by both modes, and belong to
// neither: a share-preview doc and a share-interact doc per sharing, each
// with a code per member. This file creates, reads and revokes them.

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/permission"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/crypto"
	"github.com/cozy/cozy-stack/pkg/metadata"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/gofrs/uuid/v5"
)

// CreatePreviewPermissions creates the permissions doc for previewing this sharing,
// or updates it with the new codes if the document already exists
func (s *Sharing) CreatePreviewPermissions(inst *instance.Instance) (*permission.Permission, error) {
	doc, _ := permission.GetForSharePreview(inst, s.SID)
	permissionID := ""
	if doc == nil {
		id, err := uuid.NewV7()
		if err != nil {
			return nil, err
		}
		permissionID = id.String()
	} else {
		permissionID = doc.ID()
	}

	codes := make(map[string]string, len(s.Members)-1)
	shortcodes := make(map[string]string, len(s.Members)-1)

	for i, m := range s.Members {
		// A recipient can host a file opened read-only by the owner.
		if i == 0 && (s.Owner || s.Drive) {
			continue
		}
		var err error
		var previousCode, previousShort string
		var okCode, okShort bool
		key := previewCodeKey(&m, i)

		// Checks that we don't already have a sharing code
		if doc != nil {
			previousCode, okCode = doc.Codes[key]
			previousShort, okShort = doc.ShortCodes[key]
		}

		if !okCode {
			// Use a scoped subject to avoid generating identical share codes
			// for different permission types or sharings within the same second.
			codes[key], err = inst.CreateShareCode("preview:"+s.SID+":"+key, permissionID)
			if err != nil {
				return nil, err
			}
		} else {
			codes[key] = previousCode
		}
		if !okShort {
			shortcodes[key] = crypto.GenerateRandomString(consts.ShortCodeLen)
		} else {
			shortcodes[key] = previousShort
		}
	}

	set := make(permission.Set, len(s.Rules))
	getVerb := permission.VerbSplit("GET")
	for i, rule := range s.Rules {
		set[i] = permission.Rule{
			Type:     rule.DocType,
			Title:    rule.Title,
			Verbs:    getVerb,
			Selector: rule.Selector,
			Values:   rule.Values,
		}
	}

	if doc == nil {
		md := metadata.New()
		md.CreatedByApp = s.AppSlug
		subdoc := permission.Permission{
			PID:         permissionID,
			Permissions: set,
			Metadata:    md,
		}
		return permission.CreateSharePreviewSet(inst, s.SID, codes, shortcodes, subdoc)
	}

	if doc.Metadata != nil {
		if s.AppSlug == "" {
			doc.Metadata.ChangeUpdatedAt()
		} else if err := doc.Metadata.UpdatedByApp(s.AppSlug, ""); err != nil {
			return nil, err
		}
	}
	doc.Permissions = set
	doc.Codes = codes
	doc.ShortCodes = shortcodes
	if err := couchdb.UpdateDoc(inst, doc); err != nil {
		return nil, err
	}
	return doc, nil
}

func previewCodeKey(m *Member, index int) string {
	return cmp.Or(m.Email, m.Instance, keyFromMemberIndex(index))
}

func keyFromMemberIndex(index int) string {
	return fmt.Sprintf("index:%d", index)
}

// GetInteractCode returns a sharecode that can be used for reading and writing
// the file. It uses a share-interact token.
func (s *Sharing) GetInteractCode(inst *instance.Instance, member *Member, memberIndex int) (string, error) {
	interact, err := permission.GetForShareInteract(inst, s.ID())
	if err != nil {
		if couchdb.IsNotFoundError(err) {
			return s.createInteractPermissions(inst, s.newInteractCodeKey(member, memberIndex))
		}
		return "", err
	}

	// Check if the sharing has not been revoked and accepted again, in which
	// case, we need to update the permission set.
	needUpdate := false
	set := s.CreateInteractSet()
	if !set.HasSameRules(interact.Permissions) {
		interact.Permissions = set
		needUpdate = true
	}

	// If we already have a code for this member, let's use it
	if key := s.memberCodeKey(interact.Codes, member, memberIndex); key != "" {
		if needUpdate {
			_, err := permission.CreateShareInteractSet(inst, s.SID, nil, permission.Permission{
				Permissions: set,
				Metadata:    interact.Metadata,
			})
			if err != nil {
				return "", err
			}
		}
		return interact.Codes[key], nil
	}

	// Else, create a code and add it to the permission doc
	key := s.newInteractCodeKey(member, memberIndex)
	// Use a scoped subject to avoid collisions with preview codes or other sharings
	code, err := inst.CreateShareCode("interact:"+s.SID+":"+key, permission.ShareInteractPermissionID(s.SID))
	if err != nil {
		return "", err
	}

	updated, err := permission.CreateShareInteractSet(inst, s.SID, map[string]string{key: code}, permission.Permission{
		Permissions: set,
		Metadata:    interact.Metadata,
	})
	if err != nil {
		return "", err
	}
	if stored, ok := updated.Codes[key]; ok {
		return stored, nil
	}
	return "", fmt.Errorf("share-interact code for %s was not stored in sharing %s", key, s.SID)
}

// createInteractCodes writes in one go the share-interact codes that the
// members at these indexes miss, and returns the stored codes. Written one by
// one, the codes of a large add queue on the lock of the permission doc, past
// its wait timeout.
func (s *Sharing) createInteractCodes(inst *instance.Instance, indexes []int) (map[string]string, error) {
	if len(indexes) == 0 {
		return nil, nil
	}
	interact, err := permission.GetForShareInteract(inst, s.ID())
	if err != nil && !couchdb.IsNotFoundError(err) {
		return nil, err
	}
	doc := permission.Permission{Permissions: s.CreateInteractSet()}
	if interact != nil {
		doc.Metadata = interact.Metadata
	} else {
		doc.Metadata = metadata.New()
		doc.Metadata.CreatedByApp = s.AppSlug
	}
	codes := make(map[string]string)
	for _, i := range indexes {
		m := &s.Members[i]
		if interact != nil && s.interactCodeOf(interact.Codes, m, i) != "" {
			continue
		}
		key := s.newInteractCodeKey(m, i)
		code, err := inst.CreateShareCode("interact:"+s.SID+":"+key, permission.ShareInteractPermissionID(s.SID))
		if err != nil {
			return nil, err
		}
		codes[key] = code
	}
	if len(codes) == 0 && interact != nil && doc.Permissions.HasSameRules(interact.Permissions) {
		return interact.Codes, nil
	}
	stored, err := permission.CreateShareInteractSet(inst, s.SID, codes, doc)
	if err != nil {
		return nil, err
	}
	return stored.Codes, nil
}

// interactCodeOf returns the share-interact code of a member, or "".
func (s *Sharing) interactCodeOf(codes map[string]string, m *Member, index int) string {
	return codes[s.memberCodeKey(codes, m, index)]
}

// memberCodeKey returns the key of a member's code in codes, or "". The
// member's own key comes first: its email, else its URL, else its index, as
// the codes are created. An older key counts only if no other member has it,
// so that a member with an email and a URL-only member with the same URL never
// share a code.
func (s *Sharing) memberCodeKey(codes map[string]string, m *Member, index int) string {
	for n, key := range []string{previewCodeKey(m, index), m.Email, m.Instance, keyFromMemberIndex(index)} {
		if key != "" && codes[key] != "" && (n == 0 && s.ownKeyLeadsTo(key, index) || n > 0 && !s.otherMemberHasKey(key, index)) {
			return key
		}
	}
	return ""
}

// newInteractCodeKey is the key of a new code of the member at index: its own
// key, or its index when that key finds another member.
func (s *Sharing) newInteractCodeKey(m *Member, index int) string {
	if key := previewCodeKey(m, index); s.ownKeyLeadsTo(key, index) {
		return key
	}
	return keyFromMemberIndex(index)
}

// ownKeyLeadsTo tells if the own key of the member at index finds it: two
// entries of one person may share an e-mail, and the key is then the first
// one's. An index out of the members keeps the key.
func (s *Sharing) ownKeyLeadsTo(key string, index int) bool {
	if index < 0 || index >= len(s.Members) {
		return true
	}
	for i := range s.Members {
		if previewCodeKey(&s.Members[i], i) == key {
			return i == index
		}
	}
	return true
}

func (s *Sharing) otherMemberHasKey(key string, index int) bool {
	for i, other := range s.Members {
		if i != index && (other.Email == key || other.Instance == key) {
			return true
		}
	}
	return false
}

func (s *Sharing) createInteractPermissions(inst *instance.Instance, key string) (string, error) {
	// Use a scoped subject to avoid collisions with preview codes or other sharings
	code, err := inst.CreateShareCode("interact:"+s.SID+":"+key, permission.ShareInteractPermissionID(s.SID))
	if err != nil {
		return "", err
	}
	codes := map[string]string{key: code}
	set := s.CreateInteractSet()

	md := metadata.New()
	md.CreatedByApp = s.AppSlug
	doc := permission.Permission{
		Permissions: set,
		Metadata:    md,
	}

	interact, err := permission.CreateShareInteractSet(inst, s.SID, codes, doc)
	if err != nil {
		return "", err
	}
	if stored, ok := interact.Codes[key]; ok {
		return stored, nil
	}
	return code, nil
}

// CreateInteractSet returns a set of permissions that can be used for
// share-interact.
func (s *Sharing) CreateInteractSet() permission.Set {
	set := make(permission.Set, len(s.Rules))
	getVerb := permission.ALL
	for i, rule := range s.Rules {
		set[i] = permission.Rule{
			Type:     rule.DocType,
			Title:    rule.Title,
			Verbs:    getVerb,
			Selector: rule.Selector,
			Values:   rule.Values,
		}
	}
	return set
}

// RevokePreviewPermissions ensure that the permissions for the preview page
// are no longer valid.
func (s *Sharing) RevokePreviewPermissions(inst *instance.Instance) error {
	perms, err := permission.GetForSharePreview(inst, s.SID)
	if err != nil {
		return err
	}
	now := time.Now()
	perms.ExpiresAt = &now
	return couchdb.UpdateDoc(inst, perms)
}

// RevokeInteractPermissions ensure that the permissions for interact tokens
// are no longer valid.
func (s *Sharing) RevokeInteractPermissions(inst *instance.Instance) error {
	perms, err := permission.GetForShareInteract(inst, s.SID)
	if err != nil {
		if couchdb.IsNotFoundError(err) {
			return nil
		}
		return err
	}
	now := time.Now()
	perms.ExpiresAt = &now
	return couchdb.UpdateDoc(inst, perms)
}

func (s *Sharing) RemoveInteractPermissionsForAMember(inst *instance.Instance, m *Member, memberIndex int) error {
	interact, err := permission.GetForShareInteract(inst, s.SID)
	if err != nil {
		if couchdb.IsNotFoundError(err) {
			return nil
		}
		return err
	}

	keys := []string{s.memberCodeKey(interact.Codes, m, memberIndex)}
	if keys[0] == "" && m.InstanceHost() != "" {
		// Before the keys of their own, the entries of one person shared a
		// single code: an entry without a code of its own takes theirs away.
		for i := range s.Members {
			o := &s.Members[i]
			if i != memberIndex && o.InstanceHost() == m.InstanceHost() && strings.EqualFold(o.Email, m.Email) {
				keys = append(keys, s.memberCodeKey(interact.Codes, o, i))
			}
		}
	}
	changed := false
	for _, key := range keys {
		if key != "" {
			delete(interact.Codes, key)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return couchdb.UpdateDoc(inst, interact)
}

// GetSharecode returns a sharecode for the given client that can be used to
// preview the sharing.
func GetSharecode(inst *instance.Instance, sharingID, clientID string) (string, error) {
	var s Sharing
	if err := couchdb.GetDoc(inst, consts.Sharings, sharingID, &s); err != nil {
		return "", err
	}
	member, err := s.FindMemberByInboundClientID(clientID)
	if err != nil {
		return "", err
	}
	preview, err := permission.GetForSharePreview(inst, sharingID)
	if err != nil {
		if couchdb.IsNotFoundError(err) {
			preview, err = s.CreatePreviewPermissions(inst)
		}
		if err != nil {
			return "", err
		}
	}

	for key, code := range preview.ShortCodes {
		if key == member.Instance || key == member.Email {
			return code, nil
		}
	}
	for key, code := range preview.Codes {
		if key == member.Instance || key == member.Email {
			return code, nil
		}
	}
	return "", ErrMemberNotFound
}

// FindMemberBySharecode returns the member that is linked to the sharing by
// the given sharecode
func (s *Sharing) FindMemberBySharecode(db prefixer.Prefixer, sharecode string) (*Member, error) {
	perms, err := permission.GetForSharePreview(db, s.SID)
	if err != nil {
		return nil, err
	}
	return s.FindMemberByCode(perms, sharecode)
}

// FindMemberByInteractCode returns the member that is linked to the sharing by
// the given sharecode via a share-interact permission.
func (s *Sharing) FindMemberByInteractCode(db prefixer.Prefixer, sharecode string) (*Member, error) {
	perms, err := permission.GetForShareInteract(db, s.SID)
	if err != nil {
		return nil, err
	}
	return s.FindMemberByCode(perms, sharecode)
}

// FindMemberByCode returns the member that is linked to the sharing by the
// given code.
func (s *Sharing) FindMemberByCode(perms *permission.Permission, sharecode string) (*Member, error) {
	var emailOrInstance string
	for e, code := range perms.Codes {
		if code == sharecode {
			emailOrInstance = e
			break
		}
	}
	if emailOrInstance == "" {
		for e, code := range perms.ShortCodes {
			if code == sharecode {
				emailOrInstance = e
				break
			}
		}
	}
	if m := s.memberOfCodeKey(emailOrInstance); m != nil {
		return m, nil
	}
	return nil, ErrMemberNotFound
}

func (s *Sharing) memberOfCodeKey(emailOrInstance string) *Member {
	if emailOrInstance == "" {
		return nil
	}
	// The member whose own key it is first: a URL-only member and a member
	// with an email can have the same URL.
	for i := range s.Members {
		if previewCodeKey(&s.Members[i], i) == emailOrInstance {
			return &s.Members[i]
		}
	}
	for i, m := range s.Members {
		if m.Email == emailOrInstance {
			return &s.Members[i]
		}
	}
	for i, m := range s.Members {
		if m.Instance == emailOrInstance {
			return &s.Members[i]
		}
	}
	if strings.HasPrefix(emailOrInstance, "index:") {
		i, err := strconv.Atoi(strings.TrimPrefix(emailOrInstance, "index:"))
		if err == nil && i > 0 && i < len(s.Members) {
			return &s.Members[i]
		}
	}
	return nil
}

// InteractCodeOfMember returns the share-interact code of m, an entry of the
// sharing.
func (s *Sharing) InteractCodeOfMember(inst *instance.Instance, m *Member) (string, error) {
	for i := range s.Members {
		if &s.Members[i] == m {
			return s.GetInteractCode(inst, m, i)
		}
	}
	return "", ErrMemberNotFound
}

// memberInteractCode returns the share-interact code of a member, or an
// empty string if it has none.
func (s *Sharing) memberInteractCode(inst *instance.Instance, m *Member) (string, error) {
	interact, err := permission.GetForShareInteract(inst, s.ID())
	if err != nil {
		return "", err
	}
	index := -1
	for i := range s.Members {
		if &s.Members[i] == m {
			index = i
		}
	}
	return s.interactCodeOf(interact.Codes, m, index), nil
}

// CodeMember identifies the member and whether the code belongs to a drive.
// A drive's interact code may be used for transport rather than by the member.
type CodeMember struct {
	Member *Member
	Drive  bool
}

// MemberOfCode returns the member that a code of a share-preview or
// share-interact doc was made for. The code of a revoked member is no longer
// valid, and a member that uses its code has seen the invitation.
func MemberOfCode(inst *instance.Instance, pdoc *permission.Permission, code string) (CodeMember, error) {
	parts := strings.SplitN(pdoc.SourceID, "/", 2)
	if len(parts) != 2 {
		return CodeMember{}, ErrInvalidSharing
	}
	find := (*Sharing).FindMemberBySharecode
	switch pdoc.Type {
	case permission.TypeSharePreview:
	case permission.TypeShareInteract:
		find = (*Sharing).FindMemberByInteractCode
	default:
		return CodeMember{}, ErrInvalidSharing
	}
	s, err := FindSharing(inst, parts[1])
	if err != nil {
		return CodeMember{}, err
	}

	member, err := find(s, inst, code)
	if err != nil {
		return CodeMember{}, err
	}

	if member.Status == MemberStatusRevoked {
		return CodeMember{}, permission.ErrInvalidToken
	}

	if member.Status == MemberStatusMailNotSent ||
		member.Status == MemberStatusPendingInvitation {
		member.Status = MemberStatusSeen
		_ = couchdb.UpdateDoc(inst, s)
	}
	return CodeMember{Member: member, Drive: s.Drive}, nil
}
