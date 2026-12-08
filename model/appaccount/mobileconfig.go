package appaccount

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/model/feature"
	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/crypto"
	"github.com/gofrs/uuid/v5"
)

// MobileConfigTTL is how long a link to a configuration profile stays valid.
const MobileConfigTTL = 8 * time.Minute

const serversFlag = "settings.applicative-accounts.servers"

// ErrInvalidToken is returned for a profile token that is unknown on the
// instance, or has expired.
var ErrInvalidToken = errors.New("invalid or expired token")

// Credentials are the applicative account that a configuration profile sets
// up on a phone.
type Credentials struct {
	UID      string `json:"uid"`
	Name     string `json:"name"`
	Password string `json:"password"`
}

func mobileConfigKey(inst *instance.Instance, token string) string {
	return "app-accounts:mobileconfig:" + inst.Domain + ":" + token
}

// NewMobileConfigToken keeps creds in the cache for MobileConfigTTL, and
// returns a random token that finds them on inst only, with its expiry.
func NewMobileConfigToken(inst *instance.Instance, creds Credentials) (string, time.Time, error) {
	buf, err := json.Marshal(creds)
	if err != nil {
		return "", time.Time{}, err
	}
	token := base64.RawURLEncoding.EncodeToString(crypto.GenerateRandomBytes(32))
	config.GetConfig().CacheStorage.Set(mobileConfigKey(inst, token), buf, MobileConfigTTL)
	return token, time.Now().Add(MobileConfigTTL), nil
}

// ReadMobileConfigToken returns the credentials kept for a token of
// NewMobileConfigToken, or ErrInvalidToken.
func ReadMobileConfigToken(inst *instance.Instance, token string) (*Credentials, error) {
	buf, ok := config.GetConfig().CacheStorage.Get(mobileConfigKey(inst, token))
	if !ok {
		return nil, ErrInvalidToken
	}
	var creds Credentials
	if err := json.Unmarshal(buf, &creds); err != nil {
		return nil, ErrInvalidToken
	}
	return &creds, nil
}

// MailServer is an IMAP or SMTP entry of the servers flag.
type MailServer struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Security string `json:"security"`
}

func (s *MailServer) check(protocol string) error {
	if s.Host == "" || s.Port <= 0 {
		return fmt.Errorf("invalid %s server in the %s flag", protocol, serversFlag)
	}
	return nil
}

// DAVServer is a CalDAV or CardDAV entry of the servers flag.
type DAVServer struct {
	URL string `json:"url"`
}

// Servers are the server settings that a deployment sets in the servers flag
// of its context.
type Servers struct {
	IMAP    *MailServer `json:"imap"`
	SMTP    *MailServer `json:"smtp"`
	CalDAV  *DAVServer  `json:"caldav"`
	CardDAV *DAVServer  `json:"carddav"`
}

// HasPayload reports whether a profile built from s sets up an account.
func (s Servers) HasPayload() bool {
	return (s.IMAP != nil && s.SMTP != nil) || s.CalDAV != nil || s.CardDAV != nil
}

// GetServers reads the servers flag of inst.
func GetServers(inst *instance.Instance) (Servers, error) {
	var servers Servers
	flags, err := feature.GetFlags(inst)
	if err != nil {
		return servers, err
	}
	value, ok := flags.M[serversFlag]
	if !ok {
		return servers, nil
	}
	buf, err := json.Marshal(value)
	if err != nil {
		return servers, err
	}
	err = json.Unmarshal(buf, &servers)
	return servers, err
}

type plistDict map[string]any

// MobileConfig returns an unsigned Apple configuration profile that sets up
// mail (with both IMAP and SMTP), CalDAV and CardDAV for creds, as far as
// servers configures them. Its identifiers only depend on the instance and
// the account, so that installing it again replaces it.
func MobileConfig(inst *instance.Instance, creds Credentials, servers Servers) ([]byte, error) {
	identifier := reverseDomain(inst.Domain) + ".app-accounts." + creds.UID
	var payloads []plistDict

	if servers.IMAP != nil && servers.SMTP != nil {
		if err := servers.IMAP.check("imap"); err != nil {
			return nil, err
		}
		if err := servers.SMTP.check("smtp"); err != nil {
			return nil, err
		}
		payloads = append(payloads, withPayloadKeys(plistDict{
			"EmailAccountDescription":          creds.Name,
			"EmailAccountType":                 "EmailTypeIMAP",
			"EmailAddress":                     inst.Email,
			"IncomingMailServerAuthentication": "EmailAuthPassword",
			"IncomingMailServerHostName":       servers.IMAP.Host,
			"IncomingMailServerPortNumber":     servers.IMAP.Port,
			"IncomingMailServerUseSSL":         usesTLS(servers.IMAP.Security),
			"IncomingMailServerUsername":       inst.Email,
			"IncomingPassword":                 creds.Password,
			"OutgoingMailServerAuthentication": "EmailAuthPassword",
			"OutgoingMailServerHostName":       servers.SMTP.Host,
			"OutgoingMailServerPortNumber":     servers.SMTP.Port,
			"OutgoingMailServerUseSSL":         usesTLS(servers.SMTP.Security),
			"OutgoingMailServerUsername":       inst.Email,
			"OutgoingPassword":                 creds.Password,
		}, "com.apple.mail.managed", identifier+".mail", creds.Name))
	}
	if servers.CalDAV != nil {
		payload, err := davPayload("CalDAV", servers.CalDAV.URL, inst.Email, creds)
		if err != nil {
			return nil, err
		}
		payloads = append(payloads, withPayloadKeys(payload, "com.apple.caldav.account", identifier+".caldav", creds.Name))
	}
	if servers.CardDAV != nil {
		payload, err := davPayload("CardDAV", servers.CardDAV.URL, inst.Email, creds)
		if err != nil {
			return nil, err
		}
		payloads = append(payloads, withPayloadKeys(payload, "com.apple.carddav.account", identifier+".carddav", creds.Name))
	}

	profile := withPayloadKeys(plistDict{"PayloadContent": payloads}, "Configuration", identifier, creds.Name)
	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	buf.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	buf.WriteString(`<plist version="1.0">`)
	writePlistValue(&buf, profile)
	buf.WriteString("</plist>\n")
	return buf.Bytes(), nil
}

func davPayload(prefix, rawURL, username string, creds Credentials) (plistDict, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, fmt.Errorf("invalid %s url in the %s flag", prefix, serversFlag)
	}
	useSSL := u.Scheme == "https"
	port := 443
	if !useSSL {
		port = 80
	}
	if p := u.Port(); p != "" {
		if port, err = strconv.Atoi(p); err != nil {
			return nil, fmt.Errorf("invalid %s port in the %s flag", prefix, serversFlag)
		}
	}
	return plistDict{
		prefix + "AccountDescription": creds.Name,
		prefix + "HostName":           u.Hostname(),
		prefix + "Port":               port,
		prefix + "PrincipalURL":       rawURL,
		prefix + "UseSSL":             useSSL,
		prefix + "Username":           username,
		prefix + "Password":           creds.Password,
	}, nil
}

func withPayloadKeys(payload plistDict, payloadType, identifier, displayName string) plistDict {
	payload["PayloadType"] = payloadType
	payload["PayloadIdentifier"] = identifier
	payload["PayloadUUID"] = strings.ToUpper(uuid.NewV5(uuid.NamespaceDNS, identifier).String())
	payload["PayloadVersion"] = 1
	payload["PayloadDisplayName"] = displayName
	return payload
}

func usesTLS(security string) bool {
	return !strings.EqualFold(security, "none")
}

func reverseDomain(domain string) string {
	host, _, _ := strings.Cut(domain, ":")
	labels := strings.Split(host, ".")
	slices.Reverse(labels)
	return strings.Join(labels, ".")
}

func writePlistValue(buf *bytes.Buffer, value any) {
	switch v := value.(type) {
	case string:
		buf.WriteString("<string>")
		_ = xml.EscapeText(buf, []byte(v))
		buf.WriteString("</string>")
	case int:
		fmt.Fprintf(buf, "<integer>%d</integer>", v)
	case bool:
		if v {
			buf.WriteString("<true/>")
		} else {
			buf.WriteString("<false/>")
		}
	case []plistDict:
		buf.WriteString("<array>")
		for _, item := range v {
			writePlistValue(buf, item)
		}
		buf.WriteString("</array>")
	case plistDict:
		buf.WriteString("<dict>")
		for _, key := range slices.Sorted(maps.Keys(v)) {
			buf.WriteString("<key>")
			_ = xml.EscapeText(buf, []byte(key))
			buf.WriteString("</key>")
			writePlistValue(buf, v[key])
		}
		buf.WriteString("</dict>")
	default:
		panic(fmt.Sprintf("no plist encoding for %T", value))
	}
}
