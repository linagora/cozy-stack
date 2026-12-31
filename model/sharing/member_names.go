package sharing

import (
	"github.com/cozy/cozy-stack/model/contact"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/utils"
)

// orgContacts keeps, by organization instance, the directory's contact of
// each email already asked, nil when it has none: a batch asks once.
type orgContacts map[string]map[string]*contact.Contact

// memberContacts finds the contacts of the members' emails, by normalized
// email: in the organization directory first, as Suggest does, then in the
// instance's own contacts. cache may be nil. A lookup that fails leaves its
// emails without a contact, as a name is not worth failing the request.
func memberContacts(inst *instance.Instance, emails []string, cache orgContacts) map[string]*contact.Contact {
	log := inst.Logger().WithNamespace("sharing")
	contacts := make(map[string]*contact.Contact, len(emails))
	if len(emails) == 0 {
		return contacts
	}
	if inst.HasCentralizedOrgDirectory() {
		org, err := findOrgInstance(inst)
		if err == nil && org != nil {
			err = cache.lookUp(org, emails, contacts)
		}
		if err != nil {
			log.Warnf("Cannot look the members up in the organization directory: %s", err)
		}
	}
	var others []string
	for _, email := range emails {
		if contacts[utils.NormalizeEmail(email)] == nil {
			others = append(others, email)
		}
	}
	found, err := contact.FindByEmails(inst, others)
	if err != nil {
		log.Warnf("Cannot look the members up in the contacts: %s", err)
	}
	for email, c := range found {
		contacts[email] = c
	}
	return contacts
}

// lookUp adds to contacts the directory's contacts of these emails, asking org
// only for the emails the cache has not seen.
func (cache orgContacts) lookUp(org *instance.Instance, emails []string, contacts map[string]*contact.Contact) error {
	known := cache[org.Domain]
	if known == nil {
		known = make(map[string]*contact.Contact)
	}
	var missing []string
	for _, email := range emails {
		if _, ok := known[utils.NormalizeEmail(email)]; !ok {
			missing = append(missing, email)
		}
	}
	if len(missing) > 0 {
		found, err := contact.FindByEmails(org, missing)
		if err != nil {
			return err
		}
		for _, email := range missing {
			known[utils.NormalizeEmail(email)] = found[utils.NormalizeEmail(email)]
		}
		if cache != nil {
			cache[org.Domain] = known
		}
	}
	for _, email := range emails {
		if c := known[utils.NormalizeEmail(email)]; c != nil {
			contacts[utils.NormalizeEmail(email)] = c
		}
	}
	return nil
}
