package rabbitmq

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cozy/cozy-stack/model/contact"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/orgdirectory"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/couchdb/mango"
	"github.com/cozy/cozy-stack/pkg/utils"
)

// SyncCreatedOrgContact syncs a newly created B2B user as an external contact
// into every other instance of the organization.
func SyncCreatedOrgContact(ctx context.Context, target *instance.Instance, msg UserCreatedMessage) error {
	scope, err := orgdirectory.ResolveOrganizationInstances(msg.OrganizationID, msg.OrganizationDomain)
	if err != nil {
		return fmt.Errorf("user.created: %w", err)
	}
	return syncCreatedOrgContact(ctx, target, msg, scope)
}

func syncCreatedOrgContact(ctx context.Context, target *instance.Instance, msg UserCreatedMessage, scope orgdirectory.OrganizationInstances) error {
	email := strings.TrimSpace(msg.InternalEmail)
	if email == "" {
		return fmt.Errorf("user.created: missing internalEmail for organization contact sync")
	}
	if scope.OrganizationID == "" {
		return fmt.Errorf("user.created: missing organizationId")
	}
	if target.HasCentralizedOrgDirectory() {
		var orgInst *instance.Instance
		for _, inst := range scope.Instances {
			if inst.IsOrganizationInstance() {
				orgInst = inst
				break
			}
		}
		if orgInst == nil {
			return fmt.Errorf("user.created: organization %s has no organization instance: %w", scope.OrganizationID, instance.ErrNotFound)
		}
		scope.Instances = []*instance.Instance{orgInst}
	}

	name, err := target.SettingsPublicName()
	if err != nil {
		return fmt.Errorf("user.created: resolve contact name for %s: %w", target.Domain, err)
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("user.created: missing public_name in settings for %s", target.Domain)
	}
	targetURL := target.PageURL("", nil)
	workplaceFQDN := strings.TrimSpace(msg.WorkplaceFqdn)

	var lastErr error
	for _, inst := range scope.Instances {
		if err := ctx.Err(); err != nil {
			return err
		}
		if inst.HasDomain(workplaceFQDN) {
			if target.HasCentralizedOrgDirectory() {
				continue
			}
			log.Debugf("user.created: creating contacts for own instance %s for organization contact %s", inst.Domain, targetURL)
			if err := syncExistingOrgContactsToCreatedUser(ctx, target, scope.Instances, workplaceFQDN, scope.OrganizationID); err != nil {
				log.Errorf("%v", err)
				lastErr = err
			}
			continue
		}

		if _, err := orgdirectory.UpsertManagedContact(inst, orgdirectory.ContactPatch{
			OrganizationID: scope.OrganizationID,
			Email:          email,
			Name:           name,
			CozyURL:        targetURL,
			Phone:          strings.TrimSpace(msg.Mobile),
			WorkplaceFQDN:  workplaceFQDN,
		}); err != nil {
			wrappedErr := fmt.Errorf("user.created: sync contact for %s in %s: %w", email, inst.Domain, err)
			log.Errorf("%v", wrappedErr)
			lastErr = wrappedErr
			continue
		}
		log.Infof("user.created: synced organization contact for %s in %s", email, inst.Domain)
	}

	return lastErr
}

// SyncDeletedOrgContact removes a deleted B2B user from every other instance
// of the organization.
func SyncDeletedOrgContact(ctx context.Context, msg UserDeletedMessage) error {
	email := strings.TrimSpace(msg.InternalEmail)
	if email == "" {
		return fmt.Errorf("user.deleted: missing internalEmail")
	}

	scope, err := orgdirectory.ResolveOrganizationInstances(msg.OrganizationID, msg.Domain)
	if err != nil {
		return fmt.Errorf("user.deleted: %w", err)
	}

	var lastErr error
	for _, inst := range scope.Instances {
		if err := ctx.Err(); err != nil {
			return err
		}
		if inst.HasDomain(msg.WorkplaceFqdn) {
			log.Debugf("user.deleted: skipping own instance %s for organization contact %s", inst.Domain, msg.WorkplaceFqdn)
			continue
		}

		var cards []*contact.Contact
		existing, err := findExternalOrgContactByEmail(inst, email)
		if err != nil {
			wrappedErr := fmt.Errorf("user.deleted: find external contact for %s in %s: %w", email, inst.Domain, err)
			log.Errorf("%v", wrappedErr)
			lastErr = wrappedErr
		}
		switch {
		case existing != nil:
			cards = append(cards, existing)
		case inst.HasCentralizedOrgDirectory() && !inst.IsOrganizationInstance():
			// A centralized directory writes the cards in the organization
			// instance only.
		default:
			// After a change of email, the card keeps the former one.
			cards, err = findExternalOrgContactsByInstance(inst, msg.WorkplaceFqdn)
			if err != nil {
				wrappedErr := fmt.Errorf("user.deleted: find external contact of %s in %s: %w", msg.WorkplaceFqdn, inst.Domain, err)
				log.Errorf("%v", wrappedErr)
				lastErr = wrappedErr
				continue
			}
		}
		if len(cards) == 0 {
			log.Infof("user.deleted: no external contact for %s in %s, skipping", email, inst.Domain)
			continue
		}
		for _, card := range cards {
			if err := deleteOrgContactOf(inst, card, msg.WorkplaceFqdn); err != nil {
				wrappedErr := fmt.Errorf("user.deleted: delete contact %s for %s in %s: %w", card.ID(), email, inst.Domain, err)
				log.Errorf("%v", wrappedErr)
				lastErr = wrappedErr
			}
		}
	}

	return lastErr
}

func deleteOrgContactOf(inst *instance.Instance, card *contact.Contact, workplaceFqdn string) error {
	// A card holds no date: a card of another instance is kept. A card of
	// none, such as a member of a group only, goes. Without workplaceFqdn,
	// every card that points to an instance is kept.
	if host := utils.ExtractInstanceHost(card.PrimaryCozyURL()); host != "" && host != utils.ExtractInstanceHost(workplaceFqdn) {
		log.Infof("user.deleted: the contact %s in %s is not of %s, kept", card.ID(), inst.Domain, workplaceFqdn)
		return nil
	}
	// The feed deletes the contacts it wrote.
	if _, ok := card.M[contact.CardDAVPathKey]; ok && inst.HasCommonContacts() {
		return nil
	}
	if err := couchdb.DeleteDoc(inst, card); err != nil {
		return err
	}
	log.Infof("user.deleted: deleted organization contact %s in %s", card.ID(), inst.Domain)
	return nil
}

// findExternalOrgContactsByInstance returns the external cards whose Cozy
// URL is the instance, as user.created and the groups write it.
func findExternalOrgContactsByInstance(inst *instance.Instance, workplaceFqdn string) ([]*contact.Contact, error) {
	host := utils.ExtractInstanceHost(workplaceFqdn)
	if host == "" {
		return nil, nil
	}
	// shortcut: a URL with a port or a path is not matched, and only the first
	// 100 cards of the host are read; compare by host if such cards show up.
	// No index covers cozy.url: it is read only when the email finds no card.
	var docs []*contact.Contact
	req := &couchdb.FindRequest{
		Selector: mango.Map{"cozy": mango.Map{"$elemMatch": mango.Map{
			"url": mango.Map{"$in": []string{"https://" + host, "http://" + host}},
		}}},
		Limit: 100,
	}
	err := couchdb.FindDocsUnoptimized(inst, consts.Contacts, req, &docs)
	if couchdb.IsNoDatabaseError(err) || couchdb.IsNotFoundError(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var external []*contact.Contact
	for _, doc := range docs {
		if doc.IsExternal() {
			external = append(external, doc)
		}
	}
	return external, nil
}

func syncExistingOrgContactsToCreatedUser(ctx context.Context, target *instance.Instance, instances []*instance.Instance, workplaceFqdn, organizationID string) error {
	var lastErr error
	for _, inst := range instances {
		if err := ctx.Err(); err != nil {
			return err
		}
		if inst.HasDomain(workplaceFqdn) {
			continue
		}

		input, err := externalOrgContactFromInstance(inst, organizationID)
		if err != nil {
			wrappedErr := fmt.Errorf("user.created: build existing user contact for %s: %w", inst.Domain, err)
			log.Errorf("%v", wrappedErr)
			lastErr = wrappedErr
			continue
		}

		if _, err := orgdirectory.UpsertManagedContact(target, input); err != nil {
			wrappedErr := fmt.Errorf("user.created: sync contact for %s in %s: %w", input.Email, target.Domain, err)
			log.Errorf("%v", wrappedErr)
			lastErr = wrappedErr
			continue
		}
		log.Infof("user.created: synced organization contact for %s in %s", input.Email, target.Domain)
	}
	return lastErr
}

func externalOrgContactFromInstance(inst *instance.Instance, organizationID string) (orgdirectory.ContactPatch, error) {
	settings, err := inst.SettingsDocument()
	if err != nil {
		return orgdirectory.ContactPatch{}, err
	}

	email, _ := settings.M["email"].(string)
	email = strings.TrimSpace(email)
	if email == "" {
		return orgdirectory.ContactPatch{}, fmt.Errorf("missing email in settings")
	}

	name, _ := settings.M["public_name"].(string)
	name = strings.TrimSpace(name)
	if name == "" {
		return orgdirectory.ContactPatch{}, fmt.Errorf("missing public_name in settings")
	}

	phone, _ := settings.M["phone"].(string)

	return orgdirectory.ContactPatch{
		OrganizationID: organizationID,
		Email:          email,
		Name:           name,
		CozyURL:        inst.PageURL("", nil),
		Phone:          strings.TrimSpace(phone),
		WorkplaceFQDN:  strings.TrimSpace(inst.Domain),
	}, nil
}

func findExternalOrgContactByEmail(inst *instance.Instance, email string) (*contact.Contact, error) {
	matches, err := contact.FindAllByEmail(inst, email)
	if errors.Is(err, contact.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var external []*contact.Contact
	for _, doc := range matches {
		if doc.IsExternal() {
			external = append(external, doc)
		}
	}
	if len(external) > 1 {
		return nil, fmt.Errorf("multiple external contacts found for email %s", email)
	}
	if len(external) == 1 {
		return external[0], nil
	}
	return nil, nil
}
