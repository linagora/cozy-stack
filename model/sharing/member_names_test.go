package sharing

import (
	"fmt"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/contact"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/model/instance/lifecycle"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/tests/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMemberContacts(t *testing.T) {
	if testing.Short() {
		t.Skip("an instance is required for this test: test skipped due to the use of --short flag")
	}
	config.UseTestFile(t)
	testutils.NeedCouchdb(t)
	conf := config.GetConfig()
	previous := conf.Contexts
	conf.Contexts = map[string]interface{}{
		"names-centralized": map[string]interface{}{"centralized_org_directory": true},
		"names-copied":      map[string]interface{}{},
	}
	t.Cleanup(func() { conf.Contexts = previous })

	suffix := fmt.Sprintf("%d", time.Now().UnixNano())
	orgID := "fn" + suffix
	newInstance := func(slug, contextName string) *instance.Instance {
		inst, err := lifecycle.Create(&lifecycle.Options{
			Domain: slug + ".fn.localhost", OrgID: orgID, OrgDomain: "acme-" + suffix + ".example", ContextName: contextName,
		})
		require.NoError(t, err)
		t.Cleanup(func() { _ = lifecycle.Destroy(inst.Domain) })
		return inst
	}
	org := newInstance(orgID, "names-centralized")
	alice := newInstance("alice-"+suffix, "names-centralized")
	copied := newInstance("copied-"+suffix, "names-copied")
	create := func(inst *instance.Instance, name, email string) *contact.Contact {
		c := contact.New()
		c.M["fullname"] = name
		c.M["email"] = []interface{}{map[string]interface{}{"address": email, "primary": true}}
		require.NoError(t, couchdb.CreateDoc(inst, c))
		return c
	}
	bob := create(org, "Bob Durand", "bob@acme.example")
	create(alice, "Bobby", "bob@acme.example")
	create(copied, "Bobby", "bob@acme.example")
	create(alice, "Carol Durand", "carol@friends.example")
	emails := []string{"Bob@acme.example ", "carol@friends.example", "dave@nowhere.example"}

	t.Run("own contacts without a centralized directory", func(t *testing.T) {
		contacts := memberContacts(copied, emails, nil)
		assert.Equal(t, "Bobby", contacts["bob@acme.example"].PrimaryName())
	})

	t.Run("directory first, as in Suggest, then own contacts", func(t *testing.T) {
		cache := orgContacts{}
		contacts := memberContacts(alice, emails, cache)
		assert.Equal(t, "Bob Durand", contacts["bob@acme.example"].PrimaryName())
		assert.Equal(t, "Carol Durand", contacts["carol@friends.example"].PrimaryName())
		assert.NotContains(t, contacts, "dave@nowhere.example")

		// The cache answers for the emails it has seen and asks for the others
		require.NoError(t, couchdb.DeleteDoc(org, bob))
		create(org, "Erin Durand", "erin@acme.example")
		contacts = memberContacts(alice, append(emails, "erin@acme.example"), cache)
		assert.Equal(t, "Bob Durand", contacts["bob@acme.example"].PrimaryName())
		assert.Equal(t, "Erin Durand", contacts["erin@acme.example"].PrimaryName())
	})
}
