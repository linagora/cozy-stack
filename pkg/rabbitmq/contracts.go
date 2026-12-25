package rabbitmq

import "time"

const (
	ExchangeAuth      = "auth"
	ExchangeBilling   = "billing"
	ExchangeB2B       = "b2b"
	ExchangeMigration = "migration"
	// ExchangePlatform carries the banner commands.
	ExchangePlatform = "platform"
	// ExchangeContactsCollected carries the contacts collected by the stack.
	ExchangeContactsCollected = "twake:contacts:collected"
	// ExchangeDrive carries the commands on organization drives.
	ExchangeDrive = "drive"
	// ExchangeActivity carries the CloudEvents published by the stack.
	ExchangeActivity = "activity"
	// ExchangeQuota carries the usage reports read by Twake Quota.
	ExchangeQuota = "quota"
)

const (
	QueueUserPasswordUpdated       = "stack.user.password.updated"
	QueueUserCreated               = "stack.user.created"
	QueueUserPhoneUpdated          = "stack.user.phone.updated"
	QueueDomainSubscriptionChanged = "stack.domain.subscription.changed"
	QueueUser2FAUpdated            = "stack.user.2fa.updated"
	QueueUserRecoveryEmailUpdated  = "stack.user.recovery-email.updated"
	QueueB2BUserDeleted            = "stack.b2b.user.deleted"
	QueueB2BGroupLifecycle         = "stack.b2b.group.lifecycle"
	QueueB2BMemberUpdated          = "stack.b2b.member.updated"
	QueueAppCommands               = "stack.app.commands.queue"
	QueueBannerCommands            = "stack.banner.commands"
	QueueCommonContacts            = "stack.contacts.common"
	QueueDriveCommands             = "stack.drive.commands"
	QueueQuotaStates               = "stack.quota.states"
)

const (
	RoutingKeyUserPasswordUpdated         = "user.password.updated"
	RoutingKeyB2BUserDeleted              = "domain.user.deleted"
	RoutingKeyB2BGroupCreated             = "b2b.group.created"
	RoutingKeyB2BGroupUpdated             = "b2b.group.updated"
	RoutingKeyB2BGroupDeleted             = "b2b.group.deleted"
	RoutingKeyB2BGroupMemberAdded         = "b2b.group.member.added"
	RoutingKeyB2BGroupMemberRemoved       = "b2b.group.member.removed"
	RoutingKeyB2BMemberUpdated            = "b2b.member.updated"
	RoutingKeyUserDeletionRequested       = "user.deletion.requested"
	RoutingKeyNextcloudMigrationRequested = "nextcloud.migration.requested"
	RoutingKeyNextcloudMigrationCanceled  = "nextcloud.migration.canceled"
	RoutingKeyBannerMaterialize           = "banner.materialize"
	RoutingKeyBannerClear                 = "banner.clear"
	RoutingKeyOrgDriveEnsure              = "drive.org_drive.ensure"
	RoutingKeyOrgDriveReady               = "com.twake.drive.org_drive.ready.v1"
	RoutingKeyOrgDriveRemoved             = "com.twake.drive.org_drive.removed.v1"
	RoutingKeyDriveFolderChanged          = "com.twake.drive.folder.changed.v1"
	RoutingKeyDriveFileCreated            = "com.twake.drive.file.created.v1"
	RoutingKeyDriveFileUpdated            = "com.twake.drive.file.updated.v1"
	RoutingKeyDriveFileTrashed            = "com.twake.drive.file.trashed.v1"
	RoutingKeyDriveFileRestored           = "com.twake.drive.file.restored.v1"
	RoutingKeyDriveFileMoved              = "com.twake.drive.file.moved.v1"
	RoutingKeyDriveFileCopied             = "com.twake.drive.file.copied.v1"
	RoutingKeyDriveFileDestroyed          = "com.twake.drive.file.destroyed.v1"
	RoutingKeyDriveMemberAdded            = "com.twake.drive.sharing.member.added.v1"
	RoutingKeyDriveMemberUpdated          = "com.twake.drive.sharing.member.updated.v1"
	RoutingKeyDriveMemberRemoved          = "com.twake.drive.sharing.member.removed.v1"
	RoutingKeyDriveCreated                = "com.twake.drive.sharing.drive.created.v1"
	RoutingKeyDriveRemoved                = "com.twake.drive.sharing.drive.removed.v1"
	RoutingKeyDriveDestroyed              = "com.twake.drive.sharing.drive.destroyed.v1"
	RoutingKeyDriveRestored               = "com.twake.drive.sharing.drive.restored.v1"
	RoutingKeyDriveRenamed                = "com.twake.drive.sharing.drive.renamed.v1"
	RoutingKeyQuotaPoolChanged            = "com.twake.quota.pool.changed.v1"
	RoutingKeyQuotaMemberChanged          = "com.twake.quota.member.changed.v1"
	RoutingKeyStorageUsageReported        = "storage.usage.reported"
)

// UserDeletionRequestedMessage is published when a user asks Twake to delete the account linked to the current cozy instance.
type UserDeletionRequestedMessage struct {
	WorkplaceFqdn string `json:"workplaceFqdn"`
	Reason        string `json:"reason"`
	RequestedBy   string `json:"requestedBy"`
	RequestedAt   int64  `json:"requestedAt"`
}

// NextcloudMigrationRequestedMessage is published when a user starts a
// Nextcloud to Cozy migration from the Settings UI. The external migration
// service consumes it, fetches an app audience token from the Cloudery, and
// orchestrates the transfer through the Stack's Nextcloud routes.
//
// Credentials for the Nextcloud account are stored in the io.cozy.accounts
// document referenced by AccountID. They MUST NOT be included in this
// message: the broker is not a trust boundary for secrets.
type NextcloudMigrationRequestedMessage struct {
	MigrationID   string `json:"migrationId"`
	WorkplaceFqdn string `json:"workplaceFqdn"`
	AccountID     string `json:"accountId"`
	SourcePath    string `json:"sourcePath,omitempty"`
	Timestamp     int64  `json:"timestamp"`
}

// NextcloudMigrationCanceledMessage is published when a user requests
// cancellation of an in-flight Nextcloud migration. The Stack does not
// touch the tracking document for cancel — the migration service owns
// the terminal state so there is a single writer.
type NextcloudMigrationCanceledMessage struct {
	MigrationID   string `json:"migrationId"`
	WorkplaceFqdn string `json:"workplaceFqdn"`
	Timestamp     int64  `json:"timestamp"`
}

// StorageUsageReportedMessage is published on quota with the usage of one
// account, read by Twake Quota.
type StorageUsageReportedMessage struct {
	App     string       `json:"app"`
	Account QuotaAccount `json:"account"`
	// UsedBytes is the usage of GET /settings/disk-usage: the files, trash
	// included, and their old versions.
	UsedBytes int64 `json:"usedBytes"`
	// TrashAndVersionsBytes is the part of UsedBytes in the trash or in old
	// versions.
	TrashAndVersionsBytes int64     `json:"trashAndVersionsBytes"`
	MeasuredAt            time.Time `json:"measuredAt"`
}

// QuotaAccount names the account of a usage report by exactly one of its
// fields.
type QuotaAccount struct {
	WorkplaceFqdn  string `json:"workplaceFqdn,omitempty"`
	OrganizationID string `json:"organizationId,omitempty"`
}

// CollectedContactsMessage is published on twake:contacts:collected.
type CollectedContactsMessage struct {
	UserEmail         string                   `json:"userEmail"`
	CollectedContacts []map[string]interface{} `json:"collectedContacts"`
}
