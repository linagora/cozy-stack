## RabbitMQ

Integration with RabbitMQ: configuration, topology, and handler semantics.

### Overview

Cozy Stack can consume messages from RabbitMQ and dispatch them to Go handlers. The consumers are managed by background managers which:

- establish and monitor the AMQP connection with their node (with optional TLS),
- declare exchanges and queues (if configured),
- bind queues to routing keys,
- start per-queue consumers with QoS and redelivery limits,
- dispatch deliveries to queue-specific handlers.

### Configuration

RabbitMQ is configured in `cozy.yaml` under the `rabbitmq` key.

Key fields:

- `enabled`: Enable communication with RabbitMQ nodes.
- `nodes`: Map of RabbitMQ node configuration by context
  - `<context>`:
    - `url`: AMQP URL, e.g. `amqp://guest:guest@localhost:5672/`.
    - `tls`: Optional TLS settings (`root_ca`, `insecure_skip_validation`, `server_name`).
- `exchanges[]`: List of exchanges the stack should consume from.
  - `name`: Exchange name.
  - `kind`: Exchange type (e.g. `topic`).
  - `durable`: Whether the exchange is durable.
  - `declare_exchange`: If true, the exchange is declared on startup.
  - `dlx_name`, `dlq_name`: Optional defaults for queues under this exchange.
  - `queues[]`: List of queues to consume.
    - `name`: Queue name.
    - `bindings[]`: Routing keys to bind to the exchange.
    - `declare`: If true, declare the queue on startup.
    - `prefetch`: Per-consumer QoS prefetch.
    - `delivery_limit`: x-delivery-limit for quorum queues.
    - `declare_dlx`: If true, declare the Dead Letter Exchange (DLX) on startup.
    - `declare_dlq`: If true, declare the Dead Letter Queue (DLQ) on startup.
    - `dlx_name`, `dlq_name`: Optional overrides per queue.

Example:

```yaml
rabbitmq:
  enabled: true
  nodes:
    default:
      enabled: true
      url: amqp://guest:guest@localhost:5672/
      tls:
        # root_ca: /etc/ssl/certs/ca.pem
        insecure_skip_validation: false
        # server_name: rabbit.internal
  exchanges:
    - name: auth
      kind: topic
      durable: true
      declare_exchange: false
      queues:
        - name: stack.user.password.updated
          declare: true
          declare_dlx: true
          declare_dlq: true
          dlx_name: stack.auth.dlx
          dlq_name: stack.dead.letter.user.password.updated
          dl_routing_key: password.updated.dead
          prefetch: 8
          delivery_limit: 5
          bindings:
            - user.password.updated
        - name: stack.user.created
          declare: true
          declare_dlx: true
          declare_dlq: true
          dlx_name: stack.auth.dlx
          dlq_name: stack.dead.letter.user.created
          dl_routing_key: user.created.dead
          prefetch: 8
          delivery_limit: 5
          bindings:
            - user.created
        - name: stack.user.phone.updated
          declare: true
          declare_dlx: true
          declare_dlq: true
          dlx_name: stack.auth.dlx
          dlq_name: stack.dead.letter.user.phone.updated
          dl_routing_key: user.phone.updated.dead
          prefetch: 8
          delivery_limit: 5
          bindings:
            - user.phone.updated
    - name: billing
      kind: topic
      durable: true
      declare_exchange: false
      queues:
        - name: stack.domain.subscription.changed
          declare: true
          declare_dlx: true
          declare_dlq: true
          dlx_name: stack.billing.dlx
          dlq_name: stack.dead.letter.domain.subscription.changed
          dl_routing_key: domain.subscription.changed.dead
          prefetch: 8
          delivery_limit: 5
          bindings:
            - domain.subscription.changed
    - name: b2b
      kind: topic
      durable: true
      declare_exchange: false
      queues:
        - name: stack.user.lifecycle.queue
          declare: true
          declare_dlx: true
          declare_dlq: true
          dlx_name: stack.b2b.dlx
          dlq_name: stack.dead.letter.user.lifecycle
          dl_routing_key: domain.user.deleted.dead
          prefetch: 8
          delivery_limit: 5
          bindings:
            - domain.user.deleted
        - name: stack.b2b.group.lifecycle
          declare: true
          declare_dlx: true
          declare_dlq: true
          dlx_name: stack.b2b.dlx
          dlq_name: stack.dead.letter.b2b.group.lifecycle
          dl_routing_key: b2b.group.dead
          prefetch: 8
          delivery_limit: 5
          bindings:
            - b2b.group.created
            - b2b.group.updated
            - b2b.group.deleted
            - b2b.group.member.added
            - b2b.group.member.removed
        - name: stack.app.commands.queue
          declare: true
          declare_dlx: true
          declare_dlq: true
          dlx_name: stack.b2b.dlx
          dlq_name: stack.dead.letter.app.commands
          dl_routing_key: app.installation.requested.dead
          prefetch: 8
          delivery_limit: 5
          bindings:
            - app.installation.requested
    - name: platform
      kind: topic
      durable: true
      declare_exchange: false
      queues:
        - name: stack.banner.commands
          declare: true
          declare_dlx: true
          declare_dlq: true
          dlx_name: stack.platform.dlx
          dlq_name: stack.dead.letter.banner.commands
          dl_routing_key: banner.commands.dead
          prefetch: 8
          delivery_limit: 5
          bindings:
            - banner.materialize
            - banner.clear
    - name: twake:contacts:common
      kind: fanout
      durable: true
      declare_exchange: false
      queues:
        - name: stack.contacts.common
          declare: true
          declare_dlx: true
          declare_dlq: true
          dlx_name: stack.contacts.dlx
          dlq_name: stack.dead.letter.contacts.common
          dl_routing_key: contacts.common.dead
          prefetch: 8
          delivery_limit: 5
          bindings:
            - ""
```

### Dead Letter Exchange (DLX) and Dead Letter Queue (DLQ)

The RabbitMQ integration supports Dead Letter Exchange (DLX) and Dead Letter Queue (DLQ) functionality for handling failed messages:

- **DLX (Dead Letter Exchange)**: An exchange where messages are sent when they cannot be delivered to their original destination.
- **DLQ (Dead Letter Queue)**: A queue bound to the DLX that receives failed messages for analysis or reprocessing.

#### Configuration

DLX and DLQ can be configured at both exchange and queue levels:

- **Exchange level**: Set `dlx_name` and `dlq_name` in the exchange configuration to provide defaults for all queues under that exchange.
- **Queue level**: Set `dlx_name` and `dlq_name` in the queue configuration to override exchange defaults.
- **Declaration control**: Use `declare_dlx` and `declare_dlq` flags to control whether the DLX and DLQ are automatically declared on startup.

#### Example with DLX/DLQ

```yaml
rabbitmq:
  enabled: true
  nodes:
    default:
      enabled: true
      url: amqp://guest:guest@localhost:5672/
    linagora_default:
      enabled: false
      url: amqp://guest:guest@localhost:5673/
  exchanges:
    - name: auth
      kind: topic
      durable: true
      declare_exchange: false
      queues:
        - name: stack.user.password.updated
          declare: true
          declare_dlx: true
          declare_dlq: true
          dlx_name: stack.auth.dlx
          dlq_name: stack.dead.letter.user.password.updated
          dl_routing_key: password.updated.dead
          prefetch: 8
          delivery_limit: 5
          bindings:
            - user.password.updated
        - name: stack.user.created
          declare: true
          declare_dlx: true
          declare_dlq: true
          dlx_name: stack.auth.dlx
          dlq_name: stack.dead.letter.user.created
          dl_routing_key: user.created.dead
          prefetch: 8
          delivery_limit: 5
          bindings:
            - user.created
```

#### Behavior

- When `declare_dlx: true` and a `dlx_name` is provided, the DLX is declared as a fanout exchange on startup.
- When `declare_dlq: true` and a `dlq_name` is provided, the DLQ is declared and bound to the DLX on startup.
- If queue-level `dlx_name`/`dlq_name` are not specified, exchange-level defaults are used.
- Messages that exceed the `delivery_limit` or are rejected will be sent to the DLX and routed to the DLQ.

#### Replaying a dead letter queue

A failure of CouchDB or Redis that lasts a few seconds can send a whole series of
messages to a dead letter queue, since a failed message is rejected and comes back at
once until the `delivery_limit` of its queue. For the commands of the pointers
(`stack.dead.letter.drive.pointers`), the sync of the night repairs the personal
pointers, but not the commands on the pointers of a drive, nor `drive.sharing.describe`:
replay the queue once the failure is over.

```sh
export RABBITMQ_API=http://rabbitmq:15672 RABBITMQ_USER=… RABBITMQ_PASSWORD=…
scripts/replay-dead-letters.py --dry-run     # the origins, no change
scripts/replay-dead-letters.py               # the backup is dead-letters-<date>.jsonl, or --backup FILE
scripts/replay-dead-letters.py --from-backup dead-letters-20261129-101500.jsonl
```

The script goes through the management API and needs no other dependency than
Python 3. It works on `stack.dead.letter.drive.pointers` only, and refuses any
other queue: it publishes again on the exchange `drive` with the routing key
the message first had (`drive.pointer.batch` or `drive.sharing.describe`), read
in its `x-death` header, because the handler routes by this key. The routing
key of the dead letter queue (`drive.pointers.dead`) is bound to nothing, and a
message published by the default exchange into the queue of the stack would
have the name of the queue for key. The exchange `drive` must therefore bind no
queue but the one of the stack to these keys: any other would receive the replay.

It takes at most the messages the queue holds when it starts. A message with no
readable origin, or that the exchange does not route, goes back to the end of
the dead letter queue, with its origin kept in a header.

A message is never lost. The management API acknowledges a message when it hands
it over, so the script writes it in full (body, properties, headers) in the
backup file before it publishes it. If the publication fails, the message is
also written in full on the error output, the script goes on with the next ones,
and its exit code is not 0. `--from-backup FILE` publishes again the messages of
a backup file, once the cause is fixed. It skips the ones with no readable
origin, which the run already put back in the dead letter queue.

What it does not do: it does not look at why a message failed, so a message that
fails for good (a malformed one) goes to the dead letter queue again after its
retries; and it must not run while a consumer takes the queue it fills.

### Publishers

The Stack also publishes messages to RabbitMQ. Publishers do not declare any
queue or exchange on the Stack side: the exchange must already exist on the
broker, and a queue must be bound by the consuming service. Publishes use the
AMQP `mandatory` flag, so a publish to an exchange with no matching binding
fails with `PublishReturnedError` and the caller is expected to surface the
failure to the user.

#### `auth` exchange

Routing key: `user.deletion.requested`. Published from
`POST /settings/instance/deletion/force` when a user requests permanent
deletion of their account. The payload is the `UserDeletionRequestedMessage`
struct in `pkg/rabbitmq/contracts.go`.

#### `migration` exchange

Routing key: `nextcloud.migration.requested`. Published from
`POST /remote/nextcloud/migration` when a user starts a Nextcloud-to-Cozy
bulk migration. The payload is the `NextcloudMigrationRequestedMessage`
struct in `pkg/rabbitmq/contracts.go`:

```json
{
  "migrationId": "d4e5f6a7b8c94d0ea1b2c3d4e5f6a7b8",
  "workplaceFqdn": "alice.cozy.example.com",
  "accountId": "a1b2c3d4e5f6",
  "sourcePath": "/",
  "timestamp": 1712563200
}
```

Credentials are never in the payload: they live in the `io.cozy.accounts`
document referenced by `accountId`. The Stack populates `MessageID` with the
migration ID for cross-system tracing. The consuming service is responsible
for declaring its queue, binding it to this exchange, and processing the
messages; if no queue is bound when the Stack publishes, the user receives
`503` and the tracking document is marked `failed`.

#### `activity` exchange

CloudEvents read by other apps, with the event type as routing key and
`source` `twake://drive`:

- `com.twake.drive.org_drive.ready.v1`: the reply to `drive.org_drive.ensure`,
  see below.
- `com.twake.drive.folder.changed.v1`: the activity digest of an organization
  drive, see below.
- `com.twake.drive.file.created|updated|copied|moved|trashed|restored|destroyed.v1`:
  what happens to a pointer, a file whose `metadata.externalId` names a
  document of another app. The data is the file (`id`, `instance`, `dir_id`,
  `name`, `mime`, `metadata`), with:
  - `written_by`: the app that made this write, the entry of
    `cozyMetadata.updatedByApps` dated at the write; absent for a client
    that names no app;
  - `actor`: the owner of the instance (`sub`, their OIDC id, and `email`);
    absent on an organization instance;
  - `author`: for a write made by a member of a shared drive at its owner (by
    the routes `/sharings/drives/:id/…`), the member (`instance`, and `email`
    in the sharing); absent for a write of the owner, whose `actor` is the
    owner of the instance, or of the service;
  - `by`: who made the write: `owner` (of the instance, by one of their apps
    or clients), `member` (the `author`), `link` or `other` (any other token).
    Absent, nobody is named (a replication, a worker): it is not a gesture of
    the owner. A gesture on a folder names the same person for its pointers.
    A konnector or a link of a member names no member: it is `other` on the
    instance of the owner. When that instance is on another stack, it only sees
    the drive token, and names the member;
  - `creation_proof`: on a `created`, the `proof` of the command that created
    the file, see below;
  - `drive_id` and `drive_name`: the shared drive of the instance holding the
    file;
  - `drive_members` and `drive_members_at`: on a `moved` into another shared
    drive the instance owns, the members of that drive as
    `sharing.drive.state` names them, and the time they were read. A consumer
    gives them the file at once, without waiting for `drive.sharing.describe`.
    Absent otherwise, for a drive with no member to name, and for a move to an
    instance of another organisation (the event goes to the stream of the
    organisation it left). A folder move reads each drive once;
  - `trashed`, and `updated_at`: the time of the write, so that a consumer
    keeps the latest of two gestures delivered out of order;
  - `from`: for a copy or a move, the source file (`id`, `instance`,
    `dir_id`, and for a move the `drive_id` it left); for an update, the file
    before (`id`, `instance`, and its previous `name`, which tells the suffix
    the stack gives to a name taken, "A (2)", from a rename made by a person).
  A folder moved in the same instance, or made a shared drive, changes the
  drive of the pointers below it without writing them: each of them gets a
  `file.moved`, with `from.dir_id` its own folder and `from.drive_id` the drive
  it left (empty if none), and its `cozyMetadata.updatedAt` is set to the move.
- `com.twake.drive.sharing.member.added|updated|removed.v1`: a member of a
  sharing changed, published by the instance of the owner, with the member's
  instance (`member`) and `email`. A recipient who has no instance yet (invited
  by e-mail, not accepted) has no `member`: `email` names her. A member with
  neither has no event.
- `com.twake.drive.sharing.drive.state.v1`: the reply to
  `drive.sharing.describe`, a shared drive as its owner holds it at `at`:
  `sharing_id`, `instance` (the owner), `name`, `file_ids` (its root), and
  every member in `members` (`member`, `email`, `read_only`, `status`), the
  owner first with the status `owner` (its `email` is the one of the sharing,
  else the one of the settings of the instance). On an instance of an
  organisation the owner is the organisation, not a person: it is left out. A
  member without instance has no `member`: `email` names her. A member with
  neither is left out.

### Handlers

Handlers implement a simple interface:

```go
type Handler interface {
    Handle(ctx context.Context, d amqp.Delivery) error
}
```

Returning `nil` acknowledges the message. Returning a non-nil error causes the message to be requeued (subject to broker policies and delivery limits).

A failure is nacked with requeue, and the queue's `delivery_limit` is what
bounds the retries: once it is reached the broker dead letters the message. A
handler can return an error wrapping `rabbitmq.ErrMalformed` for a message no
redelivery can fix: it is nacked without requeue, and goes to the dead letter
queue at once.

Queue names are mapped to handlers in the stack. For example:

- `user.password.updated` → updates an instance passphrase when a `user.password.updated` routing key is received.
- `user.created` → validates and processes user creation events. Writes organization contacts only on the org instance and copies no directory to new members when `centralized_org_directory` is set.
- `user.phone.updated` → updates the phone number stored in user settings.
- `domain.user.deleted` on the `b2b` exchange → removes externally managed organization contacts, except feed-owned contacts while `common_contacts` is enabled.
- `banner.materialize` and `banner.clear` on the `platform` exchange → materializes or clears a platform banner, see [Banners](banners.md).
- every message of the `twake:contacts:common` fanout exchange → writes a contact, see below.
- `drive.org_drive.ensure` on the `drive` exchange → creates or updates a shared drive on an organization instance, see below.

Message schemas are JSON and validated in the handler. Example payload for `user.password.updated`:

```json
{
  "twakeId": "string",
  "iterations": 100000,
  "hash": "base64",
  "publicKey": "base64",
  "privateKey": "cipherString",
  "key": "cipherString",
  "timestamp": 1726040000,
  "domain": "example.cozy.cloud"
}
```

Example payload for `user.created`:

```json
{
  "twakeId": "string",
  "mobile": "string",
  "internalEmail": "string",
  "iterations": 100000,
  "hash": "base64",
  "publicKey": "base64",
  "privateKey": "cipherString",
  "key": "cipherString",
  "timestamp": 1726040000,
  "workplaceFqdn": "alice.example.twake.app",
  "organizationId": "org-uuid-123",
  "organizationDomain": "example.com",
  "canUpgrade": false,
  "matrixId": "@alice:example.twake.app"
}
```

`matrixId` is optional. When it is present and well-formed, it is saved as
`matrix_id` in the instance settings document and sent to the common settings
API as the account's Matrix identity; otherwise the Matrix ID is derived from
the email local part and the instance domain.


Example payload for `b2b/domain.user.deleted`:

```json
{
  "emitter": "admin-panel",
  "type": "user.deleted",
  "workplaceFqdn": "alice.example.twake.app",
  "internalEmail": "alice@example.com",
  "reason": "user deleted",
  "organizationId": "org-uuid-123",
  "userId": "alice",
  "domain": "example.com"
}
```

The delete handler removes the single matching contact found by `internalEmail`
when `metadata.external` is true. 

Example payload for `b2b.group.created`:

```json
{
  "timestamp": "2026-06-16T10:30:00.000Z",
  "organizationId": "org123",
  "id": "engineering",
  "name": "engineering",
  "description": "Engineering team",
  "color": "#3366FF",
  "createdAt": "2026-06-16T10:30:00.000Z",
  "members": []
}
```

The Stack consumes `b2b.group.created`, `b2b.group.updated`,
`b2b.group.deleted`, `b2b.group.member.added`, and
`b2b.group.member.removed` from one lifecycle queue. Groups are replicated as
managed `io.cozy.contacts.groups` documents in every instance with the matching
`org_id`, and `b2b.group.member.added` creates the ones an instance is missing.
Group membership is stored on managed external contacts via
`relationships.groups.data`; existing generated-ID external contacts are reused
by matching email or Cozy URL.

When the context sets `centralized_org_directory`, groups are written on the
organization instance only, independently of `common_contacts`. A member contact
the feed already wrote keeps its fields and only gets the group. Sharing looks
up managed B2B groups on the organization instance even while replication is
retained. Local fallback is allowed only while replication is retained.

With centralization enabled, successful group events, including redeliveries,
schedule a `share-org-groups` run on the organization instance after the
context setting `org_groups_propagation_delay`, 30 seconds by default. Changes
made before it starts share that run, since it reads the current directory
instead of replaying events. A member removed from a group can therefore keep
access for that long. The run queues a job on each member
instance, which scans active sharings by document ID in pages, then reconciles
each affected sharing independently. Group deletion does not wait: it
immediately queues jobs naming the deleted group. Later runs also revoke it,
from the tombstone left in the organization directory, if those jobs failed.
Membership changes, group deletion and name/color changes therefore reach
member-owned sharings without local contact copies or `common_contacts`.
Direct grants and grants through another group are preserved. A member who left
a sharing, or whom its owner removed, is not invited again while they stay in
the group. Only owners
reconcile, as a recipient cannot trust the groups its owner sends: a group that a
member added to a sharing owned outside the organization is not kept up to date
yet ([#5335](https://github.com/linagora/cozy-stack/issues/5335)).
Owners notify
recipients only when a sharing changed, or when a job is retried.
Replication-retained mode continues to use local `share-group` triggers.

Organization contact deletions from B2B, the common-contacts feed and contact
reconciliation schedule the same run, even if the contact is already gone.
Removing obsolete member-directory copies does not revoke sharing access.
Propagation is asynchronous; failed jobs use the existing job retry/error handling.

Keep `centralized_org_directory: false` until deployed clients support organization
lookup. Both rollout flags must remain consistent across the organization.

Example payload for `user.phone.updated`:

```json
{
  "twakeId": "string",
  "mobile": "+33123456789",
  "internalEmail": "string",
  "workplaceFqdn": "example.twake.app"
}
```

Example message on `twake:contacts:common`, published by the contacts side
service ([ADR 043](https://github.com/linagora/twake-workplace-private/pull/1608)):

```json
{
  "audience": { "domain": "acme.com" },
  "action": "ADD",
  "path": "addressbooks/6740b0e4e0c5c1001f2ef9d1/domain-members/a1b2c3.vcf",
  "uid": "a1b2c3",
  "payload": {
    "@type": "Card",
    "name": { "full": "Alice Doe" },
    "emails": { "e1": { "address": "alice@acme.com" } },
    "vCardProps": [["x-twake-workplace-fqdn", {}, "unknown", "alice.twake.app"]]
  }
}
```

The feed carries every user and domain. The Stack writes a `domain` audience on
the organization instance whose `org_domain` matches, and a `user` audience on
the instance whose `email` matches. A message for no instance, for
an instance whose context does not set `common_contacts`, or that is malformed
(invalid JSON, no path, no payload, unknown action), is acked and dropped.

The contact is found by its CardDAV `path`, stored as `carddavPath`. A contact
the Stack wrote before the feed knew it (`metadata.external`, like a member
copied by the organization directory) is found by email and takes the path. A
contact typed by hand is never taken over: the feed writes its own beside it. `ADD` and `UPDATE` overwrite the name, emails and phones, and
keep the fields that belong to the Stack (`cozy`, `trustedForSharing`, the
groups). `x-twake-workplace-fqdn` fills `cozy` when it is empty. A message that
changes nothing writes nothing. `DELETE` removes the document.

When a sharing by email creates a contact, and `common_contacts` is set, the
Stack publishes it on the `twake:contacts:collected` fanout exchange. The
request does not wait: it pushes a job for the `share-collected-contacts`
worker, which retries a failed publish. The contacts created by a request go
in a single message, even when the request fails after creating them, since
they stay on the instance. Each one comes back on `twake:contacts:common` and
takes its path. Only contacts created by the sharing are published: a contact
that already exists locally is not backfilled.

```json
{
  "userEmail": "alice@acme.com",
  "collectedContacts": [
    { "@type": "Card", "emails": { "e1": { "address": "dave@example.org" } } }
  ]
}
```

#### Organization drives

Another app keeps a shared drive on an organization instance in sync with one
of its objects by sending `drive.org_drive.ensure` on the `drive` exchange
([ADR 009](adr/009-adr-org-drive-provisioning.md)):

```json
{
  "organizationId": "org123",
  "reference": { "source": "twake-space", "id": "3b9e2c71-5d4a-4f0e-9c8b-1a2d6e7f8091" },
  "revision": 1791106503000,
  "state": "created",
  "name": "Product launch",
  "members": [{ "email": "alice@example.net", "role": "write" }],
  "groups": [{ "id": "marketing", "role": "read" }],
  "activity": true
}
```

- The drive is created on the instance whose slug is `organizationId`, as a
  folder at its root named after `name` ("Name (2)" when the name is taken),
  and the reference is stored on its sharing.
- Provisioning is locked per organization and reference. Multiple active
  drives for one reference fail the command without changing any drive or
  publishing a reply; the error lists the conflicting sharing ids.
- A command with a higher revision than the drive's renames it. An older one
  is ignored.
- The members and groups of the drive are made to match the lists: a member is
  the contact of the organization directory with this email, and a group is
  the directory group with this id. Those who are no longer listed are
  revoked. Direct member roles use the existing read-only update methods.
  Adding members and groups uses the same conflict checks as the sharing API;
  conflicting roles are rejected, not combined. Changing the role of an already
  attached group is also rejected by the existing model. Each command is applied,
  even with the same revision, so a redelivery finishes what a failure left
  undone, invitations included.
- A drive whose sharing was revoked or whose folder was trashed is replaced by
  a new one. Its old sharing stays inactive and retains the reference and
  revision, including after the folder is permanently deleted. An active
  sharing whose folder is missing is marked inactive before its replacement
  is created.
- After a created command, the Stack replies on the `activity` exchange with
  `com.twake.drive.org_drive.ready.v1`, carrying the reference, the revision
  and the drive id (`data.drive.id`, the sharing id). `data.skipped` lists the
  members (`email`) and groups (`group_id`) that could not be put on the
  drive, with a `reason`: not in the organization directory, several contacts
  in it, or too many members. A command with the same revision gets a reply
  again. Failed invitations fail the delivery before the reply is published;
  redelivery retries the unsent invitations. A failed publish also fails the
  delivery.
- A command with `"state": "removed"` (no name, members or groups needed)
  closes the drives of the reference at once: their routes answer 403. A
  background job calls `Sharing.Revoke()`, moves the folder to the trash, and
  replies with `com.twake.drive.org_drive.removed.v1` (reference and
  revision). The normal trash-retention policy applies, through the context
  setting `fs.auto_clean_trashed_after`; without it, there is no automatic purge.
  An older revision is ignored, and a reference without a drive still gets the reply.
- A malformed command (no reference, no revision, unknown state or role) goes
  to the dead letter queue at once.
- `activity` turns on the activity digest of the drive, below. Each command
  sets it again.

#### Drive activity digest

For a drive with `activity` on, whose `ready` reply was confirmed, the Stack
counts the files that members create, update and send to the trash through
`/sharings/drives/:id/`, and publishes the counts at the end of a time window
([ADR 010](adr/010-adr-drive-activity-digest.md)):

```json
{
  "specversion": "1.0",
  "id": "5c0e9f3a-2b71-5d4e-8a96-7f1c3d2e4b50",
  "source": "twake://drive",
  "type": "com.twake.drive.folder.changed.v1",
  "time": "2026-10-12T09:15:30Z",
  "twakeorg": "org123",
  "twakeactor": "alice@example.net",
  "data": {
    "object": {
      "type": "folder",
      "id": "8ff66e0ee58e",
      "title": "Q4 assets",
      "container": { "kind": "drive", "id": "a1f0c3e2d4b5" }
    },
    "files": { "created": 1200, "updated": 3, "deleted": 0 },
    "samples": ["logo.svg", "banner.png", "brief.pdf", "budget.xlsx", "notes.md"]
  }
}
```

- There is one event per member and top folder (the folder directly under the
  root of the drive) that changed in the window. A file at the root counts
  under the root folder.
- `container.id` is the drive id of the `ready` reply.
- `samples` holds up to five file names.
- `id` is the same when a flush is retried, so a consumer can drop the events
  it has already seen.
- The window is the context setting `drive_activity.window`, 30 seconds by
  default. The counts are held in Redis, so a Stack without Redis publishes
  no digest.

#### Pointers

The queue `stack.drive.pointers` (exchange `drive`, routing key
`drive.pointer.batch`) receives the commands of a side service on pointers,
on any instances, by batches of at most 200 items:

```json
{
  "app": "docs-side-service",
  "mime": "application/vnd.twake.docs",
  "folder": "Docs",
  "items": [
    { "op": "ensure", "instance": "bob.example.net", "externalId": "0b85f827", "name": "Plan.docs-note", "role": "reader", "asOf": "2026-11-27T10:00:00.000Z" },
    { "op": "ensure", "instance": "acme.example.net", "externalId": "0b85f827", "name": "Plan.docs-note", "role": "editor", "asOf": "2026-11-27T10:00:00.000Z",
      "dirId": "b6108553", "member": "alice.example.net", "fallback": { "instance": "alice.example.net", "folder": "Docs" } },
    { "op": "remove", "instance": "erin.example.net", "externalId": "583dca89", "asOf": "2026-11-27T10:00:00.000Z" }
  ]
}
```

- An item names the pointer by `fileId`, or else by `externalId`. An
  instance holds at most one personal pointer per document, and one more in
  the tree of each shared drive it owns that holds the document. Without
  `fileId`, an item looks for its pointer among the personal ones (outside
  the trees of the drives the instance owns), unless its `scope` is `drive`,
  or it has a `member`, or it is an `ensure` whose `dirId` is in such a tree:
  it then looks in those trees only. An explicit `scope` (`personal` or
  `drive`) wins over the other two rules. A `fileId` must name a pointer of
  the same `externalId` and of the `mime` of the batch, or a copy made in
  Drive that the service takes in (marked `externalCopyOf`); any other file is
  left alone, as if the pointer was not found.
- `ensure` creates the pointer, or brings it to its name, role
  (`metadata.externalRole`) and folder (`dirId`, else `folder` at the root,
  created if missing). A pointer in the trash stays there. With `member`, the
  pointer goes to `dirId` only if `member` is a ready member with write access
  of a shared drive of the instance holding `dirId`; else the item is applied
  to `fallback`. With `onlyIfExists`, it updates the pointer but never creates
  one. With `proof`, the event of the creation of the pointer in `dirId` brings
  it back as `creation_proof`. It is not stored on the file, only in the
  job that publishes the event (`io.cozy.jobs`), and lost when the pointer exists, or goes to `fallback` or `folder`.
- `remove` destroys the pointer, `trash` and `restore` move it in and out of
  the trash. Each write names `app` in `cozyMetadata.updatedByApps`.
- `asOf` is when the service read what the command brings. The Stack keeps
  the `asOf` of the last command applied in `metadata.externalAsOf`, and
  ignores an older command. The writes of a person leave it as it is.
- `ensure` with `trashed` also puts the existing pointer in the trash, or
  takes it out.
- `sync` brings the pointers of a `scope` of an instance to a `wanted` state,
  without the service reading them. The only scope is `personal`: the pointers
  of `mime` on the instance, outside the shared drives it owns and outside the
  folders and files of the other sharings it receives (they are replicas, with
  the `externalId` of their source; its own originals stay in the scope). A pointer in the trash
  with no restore path, or whose folder is gone, is left alone too. Each wanted
  pointer (`externalId`, `name`, `role`, `onlyIfExists`, `trashed`) is ensured,
  every other pointer of the scope is removed, and so is a second file for the
  same document, all under the `asOf` of the sync. A pointer already at its
  name (but for a ` (2)` suffix), role and trash state is not written. Once
  applied, the sync leaves its `asOf` as the mark of the personal pointers of
  `mime` on the instance (a document of `io.cozy.files.pointer.syncs`): a
  command on a personal pointer, by `externalId` or by a `fileId` in that
  scope, read before the mark is ignored, whether or not the sync wrote the
  pointer. A command in a drive keeps only the guard of its pointer, and a sync
  read before the mark is ignored. A
  sync removes nothing, and moves nothing in or out of the trash, that was
  made or changed at or after its `asOf` (`createdAt`, `cozyMetadata.updatedAt`):
  a copy made in Drive meanwhile stays. A pointer in the trash without a
  restore path (in a folder put in the trash) is left alone, and an error
  reading the shared drives stops the sync before it removes anything.
  `trashed` applies to an existing pointer only: a created one is never in
  the trash.

  ```json
  { "op": "sync", "instance": "bob.example.net", "scope": "personal", "asOf": "2026-11-28T10:00:00.000Z",
    "wanted": [{ "externalId": "0b85f827", "name": "Plan.docs-note", "role": "reader" }] }
  ```

- An item that can never be applied (unknown instance, missing field) is
  logged and dropped. Any other failure sends the whole batch back to the
  queue, and its items are applied again: those already applied change
  nothing, with one limit. A removed pointer leaves no trace of its `asOf`, so
  an `ensure` older than a `remove` applied meanwhile, in a batch that comes
  back, makes the pointer again; the next sync removes it. The mark of a sync
  covers the personal pointers it removed: an `ensure` read before it does not
  make them again. There is no reply.

The same queue takes `drive.sharing.describe`,
`{ "instance": "acme.example.net", "sharing_id": "…" }`: the owner of the
shared drive publishes its `sharing.drive.state` (above). A drive the instance
does not own, or no longer has, publishes nothing.

### Lifecycle

On startup, if `rabbitmq.enabled` is true:

1. The RabbitMQ service starts a manager for every context with configuration.
2. The managers create an AMQP connection with their node (using TLS if configured) and retry with exponential backoff.
3. They declare configured exchanges and queues (if `declare_*` flags are set).
4. They declare Dead Letter Exchanges and Dead Letter Queues (if `declare_dlx`/`declare_dlq` flags are set).
5. They bind queues to their routing keys and start consumers.
6. They expose a readiness channel internally so tests can wait until consumption is active.
7. They monitor the connection and restart consumers upon reconnection.

### Adding a new queue handler

Follow these steps to introduce a new queue and its handler.

1) Define the message schema and the handler

Create a handler type that implements the `Handle(ctx, d)` method and an accompanying message struct.

```go
// Example message payload consumed from the queue
type ExampleEvent struct {
    ID        string `json:"id"`
    Action    string `json:"action"`
    Timestamp int64  `json:"timestamp"`
}

// ExampleHandler processes ExampleEvent messages
type ExampleHandler struct{}

func NewExampleHandler() *ExampleHandler { return &ExampleHandler{} }

func (h *ExampleHandler) Handle(ctx context.Context, d amqp.Delivery) error {
    var msg ExampleEvent
    if err := json.Unmarshal(d.Body, &msg); err != nil {
        return fmt.Errorf("example: invalid payload: %w", err)
    }
    if msg.ID == "" {
        return fmt.Errorf("example: missing id")
    }
    // TODO: implement business logic
    return nil // ack
}
```

2) Register the handler for a queue name

Map the queue name to the handler so the manager knows which handler to use. This usually happens where queues are built from config.

```go
switch configQueue.Name {
case "example.queue":
    handler = NewExampleHandler()
}
```

A package that `pkg/rabbitmq` cannot import registers its handler from `init`
instead. The factory gets the Stack's publisher, for handlers that reply:

```go
func init() {
    rabbitmq.RegisterHandler("example.queue", func(p rabbitmq.Publisher) rabbitmq.Handler {
        return NewExampleHandler(p)
    })
}
```

3) Configure the exchange and queue in `cozy.yaml`

Add the queue under an exchange with the routing keys to bind.

```yaml
rabbitmq:
  enabled: true
  nodes:
    default:
      url: amqp://guest:guest@localhost:5672/
  exchanges:
    - name: auth
      kind: topic
      durable: true
      declare_exchange: true
      queues:
        - name: example.queue
          declare: true
          prefetch: 8
          delivery_limit: 5
          bindings:
            - example.created
            - example.updated
```

4) Publish a message (example)

```go
ch.PublishWithContext(ctx,
    "auth",            // exchange
    "example.created", // routing key
    false, false,
    amqp.Publishing{
        DeliveryMode: amqp.Persistent,
        ContentType:  "application/json",
        Body:         []byte(`{"id":"123","action":"created","timestamp":1726040000}`),
    },
)
```

### Independent contacts rollout flags

Both context settings default to false and must be consistent across an organization:

- `common_contacts` enables the common-contacts service (feed and collected contacts).
- `centralized_org_directory` stops copying the directory to member instances.
  B2B lifecycle events still maintain the organization instance when the service is off.

Ship organization lookup with `centralized_org_directory: false` first. This keeps
replication for clients that query local contacts and groups. Enable centralization
only after clients support organization lookup and group changes propagate to their
sharings. Enabling the service alone must not stop replication. Changing either
setting does not backfill missing contacts or restore previously deleted copies.
