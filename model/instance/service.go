package instance

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/couchdb/mango"
	"github.com/cozy/cozy-stack/pkg/crypto"
	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/cozy/cozy-stack/pkg/prefixer"
	"github.com/cozy/cozy-stack/pkg/utils"
)

type InstanceService struct {
	logger logger.Logger
}

const orgInstanceListPageSize = 1000

func NewService(logger logger.Logger) *InstanceService {
	return &InstanceService{
		logger: logger,
	}
}

// Get finds an instance from its domain by using CouchDB.
func (s *InstanceService) Get(domain string) (*Instance, error) {
	var res couchdb.ViewResponse
	err := couchdb.ExecView(prefixer.GlobalPrefixer, couchdb.DomainAndAliasesView, &couchdb.ViewRequest{
		Key:         domain,
		IncludeDocs: true,
		Limit:       1,
	}, &res)
	if couchdb.IsNoDatabaseError(err) {
		return nil, ErrNotFound
	}

	if err != nil {
		return nil, err
	}

	if len(res.Rows) == 0 {
		return nil, ErrNotFound
	}

	inst := &Instance{}
	err = json.Unmarshal(res.Rows[0].Doc, inst)
	if err != nil {
		return nil, err
	}

	if err = inst.MakeVFS(); err != nil {
		return nil, err
	}

	return inst, nil
}

func (s *InstanceService) ListByOrgDomain(orgDomain string) ([]*Instance, error) {
	return s.listByOrgField("by-orgdomain", "org_domain", orgDomain)
}

func (s *InstanceService) ListByOrgID(orgID string) ([]*Instance, error) {
	return s.listByOrgField("by-orgid", "org_id", orgID)
}

func (s *InstanceService) listByOrgField(indexName, fieldName, value string) ([]*Instance, error) {
	var docs []*Instance
	var bookmark string
	for {
		var page []*Instance
		req := &couchdb.FindRequest{
			UseIndex: indexName,
			Selector: mango.Equal(fieldName, value),
			Limit:    orgInstanceListPageSize,
			Bookmark: bookmark,
		}
		res, err := couchdb.FindDocsRaw(prefixer.GlobalPrefixer, consts.Instances, req, &page)
		if err != nil {
			return nil, err
		}
		for _, inst := range page {
			if inst != nil {
				docs = append(docs, inst)
			}
		}

		nextBookmark := ""
		if res != nil {
			nextBookmark = res.Bookmark
		}
		if len(page) < orgInstanceListPageSize || nextBookmark == "" || nextBookmark == bookmark {
			return docs, nil
		}
		bookmark = nextBookmark
	}
}

// OnEmailChanged is called once a new email of the instance is saved, out of
// the lock on the email, for the drives of the instance to learn it: the
// package of the pointers sets it. Its error is wrapped in
// ErrEmailChangedHook: the email is saved, and Patch ends its work before it
// returns it.
var OnEmailChanged func(inst *Instance) error

// SetEmail stores the email of the instance owner. Organization instances
// keep no email. The lock on the email keeps two instances from taking it at
// the same time.
func (s *InstanceService) SetEmail(inst *Instance, email string) error {
	return s.SetEmailAt(inst, email, time.Time{})
}

// SetEmailAt stores the email with the date of its change in the directory,
// in the same save: a change stopped before it is done again on a replay.
// An email already there gets the date alone.
func (s *InstanceService) SetEmailAt(inst *Instance, email string, at time.Time) error {
	return s.setEmailAt(inst, email, at, nil)
}

func (s *InstanceService) setEmailAt(inst *Instance, email string, at time.Time, settings *couchdb.JSONDoc) error {
	email = utils.NormalizeEmail(email)
	if inst.IsOrganizationInstance() || email == "" {
		return nil
	}
	advance := !at.IsZero() && (inst.EmailChangedAt == nil || at.After(*inst.EmailChangedAt))
	if email == inst.Email && settings == nil && !advance {
		return nil
	}
	// A first email, at the creation or by the backfill, has no former one
	// for the drives to forget.
	replaced := inst.Email != "" && inst.Email != email
	if err := s.takeEmail(inst, email, at, advance, settings); err != nil {
		return err
	}
	if OnEmailChanged != nil && replaced {
		if err := OnEmailChanged(inst); err != nil {
			return fmt.Errorf("%w: %w", ErrEmailChangedHook, err)
		}
	}
	return nil
}

func (s *InstanceService) takeEmail(inst *Instance, email string, at time.Time, advance bool, settings *couchdb.JSONDoc) error {
	mu := config.Lock().LongOperation(prefixer.GlobalPrefixer, "instance-email/"+email)
	if err := mu.Lock(); err != nil {
		return err
	}
	defer mu.Unlock()

	docs, err := FindByEmail(email)
	if err != nil {
		return err
	}
	for _, doc := range docs {
		if doc.Domain != inst.Domain {
			return fmt.Errorf("%w: %s", ErrEmailTaken, doc.Domain)
		}
	}
	if settings != nil {
		if err := couchdb.UpdateDoc(inst, settings); err != nil {
			return err
		}
	}
	if email == inst.Email && !advance {
		return nil
	}
	inst.Email = email
	if advance {
		inst.EmailChangedAt = &at
	}
	return s.Update(inst)
}

// Update saves the changes in CouchDB.
func (s *InstanceService) Update(inst *Instance) error {
	return couchdb.UpdateDoc(prefixer.GlobalPrefixer, inst)
}

// Delete removes the instance document in CouchDB.
func (s *InstanceService) Delete(inst *Instance) error {
	return couchdb.DeleteDoc(prefixer.GlobalPrefixer, inst)
}

// CheckPassphrase confirm an instance password. A wrong one is counted, and too
// many of them block the logins.
func (s *InstanceService) CheckPassphrase(inst *Instance, pass []byte) error {
	if len(pass) == 0 {
		return ErrMissingPassphrase
	}
	if inst.IsLoginBlocked() {
		return ErrLoginBlocked
	}

	needUpdate, err := crypto.CompareHashAndPassphrase(inst.PassphraseHash, pass)
	if errors.Is(err, crypto.ErrMismatchedHashAndPassphrase) {
		inst.countFailedPassphrase()
		return ErrInvalidPassphrase
	}
	if err != nil {
		return err
	}
	// The block can have started since the first check
	if inst.IsLoginBlocked() {
		return ErrLoginBlocked
	}

	if !needUpdate {
		return nil
	}

	newHash, err := crypto.GenerateFromPassphrase(pass)
	if err != nil {
		return err
	}

	inst.PassphraseHash = newHash
	if err = s.Update(inst); err != nil {
		s.logger.WithDomain(inst.Domain).Errorf("Failed to update hash in db: %s", err)
	}
	return nil
}
