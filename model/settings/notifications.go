package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/cozy/cozy-stack/pkg/consts"
	"github.com/cozy/cozy-stack/pkg/couchdb"
	"github.com/cozy/cozy-stack/pkg/logger"
	"github.com/cozy/cozy-stack/pkg/prefixer"
)

// The frequencies of the notification mails.
const (
	MailFrequencyInstant = "instant"
	MailFrequencyDaily   = "daily"
	MailFrequencyWeekly  = "weekly"
)

// The events a user can be notified of.
const (
	NotificationItemOpened     = "drive.item.opened"
	NotificationItemDownloaded = "drive.item.downloaded"
	NotificationFileUpdated    = "drive.file.updated"
	NotificationFileCreated    = "drive.file.created"
	NotificationFolderCreated  = "drive.folder.created"
)

// NotificationPreferences is the settings document with what a user wants to
// be notified of.
type NotificationPreferences struct {
	DocID  string                      `json:"_id,omitempty"`
	DocRev string                      `json:"_rev,omitempty"`
	Mail   MailNotificationPreferences `json:"mail"`
}

// MailNotificationPreferences tells which events are sent by mail, and when.
type MailNotificationPreferences struct {
	Frequency string          `json:"frequency"`
	Events    map[string]bool `json:"events"`
}

// ID implements the couchdb.Doc interface.
func (p *NotificationPreferences) ID() string { return p.DocID }

// Rev implements the couchdb.Doc interface.
func (p *NotificationPreferences) Rev() string { return p.DocRev }

// DocType implements the couchdb.Doc interface.
func (p *NotificationPreferences) DocType() string { return consts.Settings }

// SetID implements the couchdb.Doc interface.
func (p *NotificationPreferences) SetID(id string) { p.DocID = id }

// SetRev implements the couchdb.Doc interface.
func (p *NotificationPreferences) SetRev(rev string) { p.DocRev = rev }

// Clone implements the couchdb.Doc interface.
func (p *NotificationPreferences) Clone() couchdb.Doc {
	cloned := *p
	cloned.Mail.Events = maps.Clone(p.Mail.Events)
	return &cloned
}

// Fetch implements the permission.Fetcher interface.
func (p *NotificationPreferences) Fetch(field string) []string { return nil }

// DefaultNotificationPreferences returns the preferences of a user who has
// never saved theirs.
func DefaultNotificationPreferences() *NotificationPreferences {
	return &NotificationPreferences{
		DocID: consts.NotificationsSettingsID,
		Mail: MailNotificationPreferences{
			Frequency: MailFrequencyInstant,
			Events: map[string]bool{
				NotificationItemOpened:     true,
				NotificationItemDownloaded: true,
				NotificationFileUpdated:    false,
				NotificationFileCreated:    false,
				NotificationFolderCreated:  false,
			},
		},
	}
}

// GetNotificationPreferences returns the saved preferences, or the default
// ones, without a revision, when there are none. A saved document that is not
// valid gives the default ones with its revision, so that a save repairs it.
func GetNotificationPreferences(db prefixer.Prefixer) (*NotificationPreferences, error) {
	prefs := DefaultNotificationPreferences()
	err := couchdb.GetDoc(db, consts.Settings, consts.NotificationsSettingsID, prefs)
	if couchdb.IsNotFoundError(err) {
		return DefaultNotificationPreferences(), nil
	}
	var typeErr *json.UnmarshalTypeError
	if err != nil && !errors.As(err, &typeErr) {
		return nil, err
	}
	if err == nil {
		err = prefs.Mail.Validate()
	}
	if err != nil {
		logger.WithDomain(db.DomainName()).WithNamespace("settings").
			Warnf("Invalid notification preferences, the default ones are used: %s", err)
		defaults := DefaultNotificationPreferences()
		defaults.SetRev(prefs.Rev())
		return defaults, nil
	}
	return prefs, nil
}

// Validate checks that the frequency is known, and that each event has its
// choice.
func (m *MailNotificationPreferences) Validate() error {
	frequencies := []string{MailFrequencyInstant, MailFrequencyDaily, MailFrequencyWeekly}
	if !slices.Contains(frequencies, m.Frequency) {
		return fmt.Errorf("invalid frequency %q", m.Frequency)
	}
	known := DefaultNotificationPreferences().Mail.Events
	for event := range known {
		if _, ok := m.Events[event]; !ok {
			return fmt.Errorf("missing event %q", event)
		}
	}
	for event := range m.Events {
		if _, ok := known[event]; !ok {
			return fmt.Errorf("unknown event %q", event)
		}
	}
	return nil
}
