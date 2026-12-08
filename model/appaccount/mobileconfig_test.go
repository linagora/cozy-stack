package appaccount

import (
	"strings"
	"testing"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/cache"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type shortTTLCache struct {
	cache.Cache
	ttl time.Duration
}

func (c *shortTTLCache) Set(key string, data []byte, expiration time.Duration) {
	c.ttl = expiration
	c.Cache.Set(key, data, time.Millisecond)
}

func TestMobileConfigToken(t *testing.T) {
	config.UseTestFile(t)
	alice := &instance.Instance{Domain: "alice.example.net"}
	creds := Credentials{UID: "alice_c12345678", Name: "iPhone", Password: "AbC3@-2xYz!"}

	t.Run("Found", func(t *testing.T) {
		token, _, err := NewMobileConfigToken(alice, creds)
		require.NoError(t, err)
		assert.NotContains(t, token, creds.Password)
		got, err := ReadMobileConfigToken(alice, token)
		require.NoError(t, err)
		assert.Equal(t, creds, *got)
	})

	t.Run("OtherInstance", func(t *testing.T) {
		token, _, err := NewMobileConfigToken(alice, creds)
		require.NoError(t, err)
		bob := &instance.Instance{Domain: "bob.example.net"}
		_, err = ReadMobileConfigToken(bob, token)
		assert.ErrorIs(t, err, ErrInvalidToken)
	})

	t.Run("Expired", func(t *testing.T) {
		cfg := config.GetConfig()
		shortTTL := &shortTTLCache{Cache: cache.NewInMemory()}
		previous := cfg.CacheStorage
		cfg.CacheStorage = shortTTL
		t.Cleanup(func() { cfg.CacheStorage = previous })

		token, _, err := NewMobileConfigToken(alice, creds)
		require.NoError(t, err)
		assert.Equal(t, MobileConfigTTL, shortTTL.ttl)
		time.Sleep(5 * time.Millisecond)
		_, err = ReadMobileConfigToken(alice, token)
		assert.ErrorIs(t, err, ErrInvalidToken)
	})
}

func TestMobileConfig(t *testing.T) {
	inst := &instance.Instance{Domain: "alice.example.net", Email: "alice@example.com"}
	creds := Credentials{UID: "alice_c12345678", Name: "iPhone <Alice>", Password: "AbC3@-2xYz!"}
	imap := &MailServer{Host: "imap.example.com", Port: 993, Security: "SSL/TLS"}
	smtp := &MailServer{Host: "smtp.example.com", Port: 587, Security: "STARTTLS"}
	caldav := &DAVServer{URL: "https://dav.example.com/calendars/"}
	carddav := &DAVServer{URL: "https://dav.example.com:8443/contacts/"}

	payloadTypes := func(t *testing.T, servers Servers) []string {
		t.Helper()
		profile, err := MobileConfig(inst, creds, servers)
		require.NoError(t, err)
		var types []string
		for _, typ := range []string{"com.apple.mail.managed", "com.apple.caldav.account", "com.apple.carddav.account"} {
			if strings.Contains(string(profile), "<string>"+typ+"</string>") {
				types = append(types, typ)
			}
		}
		return types
	}

	t.Run("AllProtocols", func(t *testing.T) {
		servers := Servers{IMAP: imap, SMTP: smtp, CalDAV: caldav, CardDAV: carddav}
		assert.Equal(t, []string{"com.apple.mail.managed", "com.apple.caldav.account", "com.apple.carddav.account"}, payloadTypes(t, servers))

		profile, err := MobileConfig(inst, creds, servers)
		require.NoError(t, err)
		assert.Contains(t, string(profile), "<key>PayloadIdentifier</key><string>net.example.alice.app-accounts.alice_c12345678</string>")
		assert.Contains(t, string(profile), "<key>IncomingMailServerPortNumber</key><integer>993</integer>")
		assert.Contains(t, string(profile), "<key>OutgoingMailServerPortNumber</key><integer>587</integer>")
		assert.Contains(t, string(profile), "<key>CardDAVPort</key><integer>8443</integer>")
		assert.Contains(t, string(profile), "<string>iPhone &lt;Alice&gt;</string>")
	})

	t.Run("MailNeedsBothIMAPAndSMTP", func(t *testing.T) {
		assert.Empty(t, payloadTypes(t, Servers{IMAP: imap}))
		assert.Equal(t, []string{"com.apple.caldav.account"}, payloadTypes(t, Servers{SMTP: smtp, CalDAV: caldav}))
	})

	t.Run("MailUsesTLSUnlessNone", func(t *testing.T) {
		noSecurity := &MailServer{Host: "imap.example.com", Port: 993}
		noTLS := &MailServer{Host: "smtp.example.com", Port: 25, Security: "None"}
		profile, err := MobileConfig(inst, creds, Servers{IMAP: noSecurity, SMTP: noTLS})
		require.NoError(t, err)
		assert.Contains(t, string(profile), "<key>IncomingMailServerUseSSL</key><true/>")
		assert.Contains(t, string(profile), "<key>OutgoingMailServerUseSSL</key><false/>")
	})

	t.Run("RejectAnUnusableServer", func(t *testing.T) {
		for name, servers := range map[string]Servers{
			"mail without host":  {IMAP: &MailServer{}, SMTP: smtp},
			"dav without url":    {CalDAV: &DAVServer{}},
			"dav without scheme": {CardDAV: &DAVServer{URL: "dav.example.com/contacts/"}},
		} {
			_, err := MobileConfig(inst, creds, servers)
			assert.Error(t, err, name)
		}
	})

	t.Run("SameIdentifiersOnEachInstall", func(t *testing.T) {
		servers := Servers{CardDAV: carddav}
		first, err := MobileConfig(inst, creds, servers)
		require.NoError(t, err)
		second, err := MobileConfig(inst, creds, servers)
		require.NoError(t, err)
		assert.Equal(t, first, second)
	})
}
