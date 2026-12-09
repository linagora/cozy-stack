package session

import (
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/cozy/cozy-stack/model/instance"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/cozy/cozy-stack/pkg/utils"
	"github.com/mssola/user_agent"
	maxminddb "github.com/oschwald/maxminddb-golang"
)

// LoginEntry stores informations associated with a new login. It is useful to
// provide the user with informations about the history of all the logins that
// may have happened on its domain.
type LoginEntry struct {
	DocID       string `json:"_id,omitempty"`
	DocRev      string `json:"_rev,omitempty"`
	SessionID   string `json:"session_id"`
	IP          string `json:"ip"`
	City        string `json:"city,omitempty"`
	Subdivision string `json:"subdivision,omitempty"`
	Country     string `json:"country,omitempty"`
	// XXX No omitempty on os and browser, because they are indexed in couchdb
	UA                 string    `json:"user_agent"`
	OS                 string    `json:"os"`
	Browser            string    `json:"browser"`
	ClientRegistration bool      `json:"client_registration"`
	CreatedAt          time.Time `json:"created_at"`
}

// DocType implements couchdb.Doc
func (l *LoginEntry) DocType() string { return consts.SessionsLogins }

// ID implements couchdb.Doc
func (l *LoginEntry) ID() string { return l.DocID }

// SetID implements couchdb.Doc
func (l *LoginEntry) SetID(v string) { l.DocID = v }

// Rev implements couchdb.Doc
func (l *LoginEntry) Rev() string { return l.DocRev }

// SetRev implements couchdb.Doc
func (l *LoginEntry) SetRev(v string) { l.DocRev = v }

// Clone implements couchdb.Doc
func (l *LoginEntry) Clone() couchdb.Doc {
	clone := *l
	return &clone
}

// geoDB is the GeoIP database, opened once for a version of its file: opening
// it maps the whole file, which each login did before.
var geoDB struct {
	sync.Mutex
	path   string
	file   os.FileInfo
	reader *maxminddb.Reader
}

// openGeoDB returns the reader of the GeoIP database at path, opened again
// when the file is replaced (as geoipupdate does) or modified.
func openGeoDB(path string) (*maxminddb.Reader, error) {
	file, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	geoDB.Lock()
	defer geoDB.Unlock()
	if geoDB.reader != nil && geoDB.path == path && os.SameFile(geoDB.file, file) &&
		geoDB.file.ModTime().Equal(file.ModTime()) && geoDB.file.Size() == file.Size() {
		return geoDB.reader, nil
	}
	reader, err := maxminddb.Open(path)
	if err != nil {
		return nil, err
	}
	// The former reader may still be in use by a lookup: it is not closed
	// here, its finalizer unmaps the file once the GC collects it.
	geoDB.path, geoDB.file, geoDB.reader = path, file, reader
	return reader, nil
}

func lookupIP(ip, locale string) (city, subdivision, country, timezone string) {
	geodb := config.GetConfig().GeoDB
	if geodb == "" {
		return
	}
	db, err := openGeoDB(geodb)
	if err != nil {
		logger.WithNamespace("sessions").Errorf("cannot open the geodb: %s", err)
		return
	}

	var record struct {
		City struct {
			Names map[string]string `maxminddb:"names"`
		} `maxminddb:"city"`
		Subdivisions []struct {
			Names map[string]string `maxminddb:"names"`
		} `maxminddb:"subdivisions"`
		Country struct {
			Names map[string]string `maxminddb:"names"`
		} `maxminddb:"country"`
		Location struct {
			TimeZone string `maxminddb:"time_zone"`
		} `maxminddb:"location"`
	}

	err = db.Lookup(net.ParseIP(ip), &record)
	if err != nil {
		logger.WithNamespace("sessions").Infof("cannot lookup %s: %s", ip, err)
		return
	}
	if c, ok := record.City.Names[locale]; ok {
		city = c
	} else if c, ok := record.City.Names["en"]; ok {
		city = c
	}
	if len(record.Subdivisions) > 0 {
		if s, ok := record.Subdivisions[0].Names[locale]; ok {
			subdivision = s
		} else if s, ok := record.Subdivisions[0].Names["en"]; ok {
			city = s
		}
	}
	if c, ok := record.Country.Names[locale]; ok {
		country = c
	} else if c, ok := record.Country.Names["en"]; ok {
		country = c
	}
	timezone = record.Location.TimeZone
	return
}

// StoreNewLoginEntry creates a new login entry in the database associated with
// the given instance.
func StoreNewLoginEntry(i *instance.Instance, sessionID, clientID string,
	req *http.Request, logMessage string,
) error {
	return storeLoginEntry(i, sessionID, clientID, utils.ClientIP(req), req.UserAgent(), logMessage)
}

// StoreNewLoginEntryInBackground is StoreNewLoginEntry without making the
// request wait for the write: the error is logged.
func StoreNewLoginEntryInBackground(i *instance.Instance, sessionID, clientID string,
	req *http.Request, logMessage string,
) {
	ip, userAgent := utils.ClientIP(req), req.UserAgent()
	go func() {
		defer func() {
			if r := recover(); r != nil {
				i.Logger().WithNamespace("loginaudit").
					Errorf("Could not store session history %q: panic: %v", sessionID, r)
			}
		}()
		if err := storeLoginEntry(i, sessionID, clientID, ip, userAgent, logMessage); err != nil {
			i.Logger().WithNamespace("loginaudit").
				Errorf("Could not store session history %q: %s", sessionID, err)
		}
	}()
}

func storeLoginEntry(i *instance.Instance, sessionID, clientID, ip, rawUserAgent, logMessage string) error {
	city, subdivision, country, timezone := lookupIP(ip, i.Locale)
	ua := user_agent.New(rawUserAgent)
	os := ua.OS()
	browser, _ := ua.Browser()
	if strings.Contains(rawUserAgent, "CozyDrive") {
		browser = "CozyDrive"
	}

	createdAt := time.Now()
	i.Logger().WithNamespace("loginaudit").
		Infof("New connection from %s at %s (%s)", ip, createdAt, logMessage)
	if timezone != "" {
		if loc, err := time.LoadLocation(timezone); err == nil {
			createdAt = createdAt.In(loc)
		}
	}

	l := &LoginEntry{
		IP:                 ip,
		SessionID:          sessionID,
		City:               city,
		Subdivision:        subdivision,
		Country:            country,
		UA:                 rawUserAgent,
		OS:                 os,
		Browser:            browser,
		ClientRegistration: clientID != "",
		CreatedAt:          createdAt,
	}
	return couchdb.CreateDoc(i, l)
}
