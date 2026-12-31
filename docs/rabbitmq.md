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
        - name: stack.b2b.member.updated
          declare: true
          declare_dlx: true
          declare_dlq: true
          dlx_name: stack.b2b.dlx
          dlq_name: stack.dead.letter.b2b.member.updated
          dl_routing_key: b2b.member.updated.dead
          prefetch: 8
          delivery_limit: 5
          bindings:
            - b2b.member.updated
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

### Publishers

The Stack also publishes messages to RabbitMQ. Publishers do not declare any
queue or exchange when they publish: the exchange must already exist on the
broker, or be listed in `exchanges` with `declare_exchange: true` so that the
Stack declares it on startup, and a queue must be bound by the consuming
service. Publishes use the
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
- [Pointer file events](#drive-pointers-and-the-docs-side-service): trash and
  restore for Docs and Grist.

#### `quota` exchange

Routing key: `storage.usage.reported`, read by Twake Quota
([ADR 076](https://github.com/linagora/twake-adr/pull/8)). Each instance with
an `org_id` (the members' instances and the organization's own) reports its
drive usage, as plain JSON. An instance without one has no pool in Twake
Quota, which would drop its report. The payload is the `StorageUsageReportedMessage` struct in
`pkg/rabbitmq/contracts.go`:

```json
{
  "app": "drive",
  "account": { "workplaceFqdn": "alice.acme.twake.app" },
  "usedBytes": 473956352,
  "trashAndVersionsBytes": 52428800,
  "measuredAt": "2026-11-17T10:00:00Z"
}
```

- `account` is `{ "workplaceFqdn": <domain> }` for a member's instance, and
  `{ "organizationId": <org_id> }` for the organization's instance (the one
  whose slug is its `org_id`).
- `usedBytes` is `used` in `GET /settings/disk-usage`: the files, trash
  included, and their old versions. `trashAndVersionsBytes` is the part of it
  in the trash and in old versions.
- `measuredAt` is when the usage was read.
- After a change that can move these figures (a file created, deleted,
  resized, put in or taken out of the trash, an old version created or
  deleted), the instance is reported once, at the end of a window: the
  changes made during the window go in the same report. A rename, a move or
  a metadata change opens no window. Every instance of an organization is reported again every day.
- It is off by default, turned on per context by `drive_usage.enabled`, and
  the window is `drive_usage.window`, 5 minutes by default. The windows and
  the schedule are held in Redis, so a Stack without Redis reports nothing.
  The reports fail until Twake Quota has bound its queue to the routing key:
  turn the setting on once Twake Quota runs.

### Drive pointers and the Docs side service

A pointer is a Drive file that refers to a document in Docs. Stack reports
what happened to the **file**. Docs decides who can access the **document**.
The side service reads events and sends commands back to Stack.

This describes [Stack's pointer code](../model/pointer/) and the
[Docs side service at 88c8e78](https://github.com/linagora/twake-docs-side-service/tree/88c8e78de3b676a91e54f5a74a272df6c0dce662/src).
**Only trash, restore, destruction, rename, the move into or out of a drive on one
stack, the copy, the creation asked from Drive and the members of a drive
have both a Stack publisher and a service reader here.** A queue name, a parser or a service binding does not mean that Stack
handles the command or emits the corresponding event.

#### File events published by Stack

Stack publishes CloudEvents on `activity`. The service binds its
`twake-docs-side-service` queue to the event types and checks the exchange
and routing key. For these events the routing key and `type` are
`com.twake.drive.file.trashed.v1`, `com.twake.drive.file.restored.v1` or,
for a pointer a person renamed within its folder when the stack setting
`pointers.rename_events` is on (off by default),
`com.twake.drive.file.updated.v1`, whose `from` gives the `id`, `instance`
and `name` of the file before. The service takes the new name as the title
of the document, or sends the title back to the file with an `ensure` that
names its `fileId`. Stack renames a pointer for a command out of any
request, so that rename publishes nothing.

When the service may not trash the document, it sends a `restore` that
names the `fileId` of the pointer. A folder a person puts in the trash, or
takes out of it, publishes `com.twake.drive.file.trashed.v1` or
`com.twake.drive.file.restored.v1` for each pointer under it, in the trash
(or out of it) when its job reads it, with the person of the gesture and
`updated_at` its time. The same job as for a folder that changes drive
reads the tree, one page at a time, and a retry sends the same events under
the same IDs. A pointer trashed with its folder stays with it: no command
takes it out of the trash, the folder brings it back. A pointer a person
destroys (`DELETE /files/trash/:id`, or `permanent_delete` in a `PATCH`
of the files or of a drive, as Drive does) publishes
`com.twake.drive.file.destroyed.v1` when `pointers.senders` is set, with
the fields of the trashed event;
the destruction of a folder, the emptying of the trash and the cleaning of
an old trash publish nothing.

A pointer a person moves to another folder of the same instance, or to
another instance of the same stack, through `POST /sharings/drives/move`,
publishes `com.twake.drive.file.moved.v1` when the move changes its drive
(the closest one above its folder): `drive_id` and `drive_name` name the
drive it entered, absent for the personal space, and `from` gives its `id`,
`instance`, `dir_id`, `name` and the `drive_id` it left, absent for the
personal space. Across instances, the instance that publishes is the one
the pointer arrived on, the file there takes the identity of the document,
and `from` names the instance and the file it left. It
is published
only with `pointers.commands: true`. The service takes the document in or
out of the drive in Docs, which gives its members the access, or takes it
back. No list of members is sent: Docs takes it from the state of the
drive. When Docs refuses the move, the service sends the pointer back with
an `ensure` that names its `fileId`, the `dirId` it came from (`from.dir_id`)
and the `refusedDirId` the move put it in (`dir_id`), or a `trash` or a
`remove` of that `fileId`. Across instances, it removes the file where it
arrived and sends to the instance it left an `ensure` with the `dirId` it
came from, without `fileId`, `proof` or `refusedDirId`.

A folder that changes drive, moved through `POST /sharings/drives/move` or
made a drive (`POST /sharings/drives` with a `folder_id`, or a drive nested
in another one), publishes the
same event for each pointer under it, out of the trash, not in a drive
inside the folder and not the root of a single-file drive. The pointer
stays in its folder: `from.dir_id` is its `dir_id`, and `updated_at` is the
time of the gesture. A job reads the tree of the folder by folder ID, never
by path, one page at a time, so a folder renamed meanwhile is read on;
a retry sends the same events under the same IDs. A folder moved to another instance of the stack moves its pointers
one by one, each with the identity of its document, and each is told as a
pointer moved alone across instances, from the folder it was in. As the
move destroys the folders it left, Stack keeps for such a pointer the
closest drive it left, before it leaves: when Docs refuses the move, the
move back (the `dirId` of the event) puts it at the root of that drive,
under a free name, with the same checks as a pointer moved alone (a day,
once, read after the move). The same move back again, in a batch sent
again, is done and writes nothing, whatever the person did with the
pointer since. A pointer whose folder was not in a drive, or
whose closest drive is revoked, has its root in the trash, or went with the
move, comes back nowhere: Stack refuses the move back and the `remove` that comes with it in
the batch, and the pointer stays where it arrived. A `remove` of that
`fileId` sent alone, without its move back, takes it out of both instances. A pointer of a folder moved within one
instance keeps its own folder (`from.dir_id` is its `dir_id`): there is no
folder to put it back in, and the service leaves it there.

A pointer a person copies, with `POST /files/:id/copy`, the copy route of a
shared drive or `POST /sharings/drives/move` with `copy: true` (one file,
or the files of a folder copied, to the same instance or another one of
the stack), becomes a copy waiting for its own document: it keeps the
document copied as `externalId`, with `externalCopyOf` set to that same
document, and its mime type, with no role. The instance of the copy
publishes `com.twake.drive.file.copied.v1`, with `drive_id` and
`drive_name` of the closest drive the copy is in, absent for the personal
space, and nothing for a copy in no known place. Both happen only with
`pointers.commands: true`: without it, the copy is a plain file.
The files of a folder moved are no copies. The service makes the document
of the copy in Docs and sends an `ensure` of that new document that names
the `fileId` of the copy, with `onlyIfExists`: Stack takes the copy in, with
that identity and role (`owner` when the `ensure` gives none), whatever
the person did to it meanwhile (only a
name the person gave stays). When Docs refuses, it sends a `trash` or a
`remove` of that `fileId` under the document copied; a copy in the trash
stays a copy.

The envelope has `specversion: "1.0"`, `source: "twake://drive"`, an event
`id`, `type`, `time`, optional `twakeorg` and `data`:

- `data.instance` and `data.id` identify the Stack instance and file.
  Stack also sends `name`, `mime`, `updated_at` and, when present, `dir_id`.
- `data.metadata.externalId` identifies the Docs document. Stack builds
  this metadata from the file's protected `pointer` field, not user-supplied
  metadata. It includes `externalRole` and `externalCopyOf` when set. The
  service ignores a different MIME type or a missing or invalid external ID.
  A role shown in Drive does not grant access in Docs.
- `data.by` is `owner`, `member`, `link` or `other` (including service writes).
  For owner and member actions, `actor.sub` identifies the instance owner
  when available, not the acting member. There is no such owner on an
  organization instance. For a member, `author.instance` identifies the
  member. Both objects can include `email`. The service does not attribute
  link, other or unattributed actions to the owner.

`com.twake.drive.file.created.v1` is published for a pointer Stack created
from an `ensure` with `dirId` and `proof`, and for no other creation. It has
no `by`: Stack wrote for the service. It carries `written_by` (the `app` of
the sender), `creation_proof` (the `proof` of the command, as it came) and,
in a shared drive, `drive_id` and `drive_name` (of the closest drive, for
nested drives). Its ID is drawn from the file. Stack writes a pending
record, which only it reads, before the pointer, and drops it once the event
is sent: a redelivery that finds the pointer publishes the event again,
under the same ID, while it is pending. The service gives the proof back to
Docs, which checks it. Stack does not keep the proof on the file; it stays
in the pending record and in the message of the `pointer-events` job, in
the `io.cozy.jobs` document of the instance, which a client with a
permission on that doctype can read; alone, it gives nothing without the
credentials of the side service at Docs.

#### Member events published by Stack

With `pointers.member_events: true` (off by default), the owner of a shared
drive publishes `com.twake.drive.sharing.member.removed.v1` when a member
is revoked or leaves, also when the drive is being removed, and
`.updated.v1` when she gets or loses the read-only flag. These are
published for every drive, whatever its pointers and the apps of the
instance: the pointers that made the service give the documents may have
left the drive since, and a writing given back changes only a row a loss
may have told. `.added.v1` when a member accepts is published only when the
drive holds a pointer of a mime type of a configured sender that an app of
the instance declares. Without a configured sender, nothing is published.
Only a member who has accepted is published: an invitation, and its
revocation, are not. `time` is when the change is saved; `data` has
`sharing_id`, `instance` (the owner), `owner: true`, `drive: true`,
`member` (the URL of her instance), `email`, `read_only` and `status`. The
request reads whether the drive holds such a pointer once per operation,
and the `pointer-events` job publishes what was pushed. The service gives the members of the drive the
documents of the drive, and keeps one member per `email`.

The events are the changes of the table of the members the service should
keep, read before and after each operation:

- Two entries with the same instance (the host of `member`) or the same
  `email` are one person.
- A row is the `email` of a ready entry with an instance, as in
  `sharing.drive.state`. A ready entry without an instance (an e-mail
  delegated to an open sharing) makes no row and gives none its right.
- A row tells the right and the `member` of one ready entry of the person
  of a ready entry with its e-mail: a writing one if any, else one with
  that e-mail.
- A row that goes is published as `.removed.v1`, one event ID per e-mail,
  a row that comes as `.added.v1`. A row whose right or `member` changes is
  published as `.updated.v1`, with the status `ready`.

A revocation and a read-only flag added first write a trace of each event
in `io.cozy.pointers.syncs`, and fail if one cannot be written. On a
conflict, the table is read again on the saved sharing. The event is dated
once the sharing is saved, so a `sharing.drive.state` read before the save
is older. The `pointer-member-loss` worker sends it again, under the same
ID, until RabbitMQ confirms it: 10 minutes after the trace, then twice as
long each time up to 4 hours, and in a daily pass. Each sending is dated
anew, right before the worker reads the drive, as `at` of a drive state. An
event is sent only while the table still tells it: an update whose row
changed since is not sent, and a removal whose row came back sends that row
as `.updated.v1` instead, under its own ID. A drive gone keeps its removals
only.
The logs name the drive only.

With `pointers.drive_events: true` (off by default, and on its own: it does not
need `member_events`), the owner publishes
`com.twake.drive.sharing.drive.created.v1` when a shared drive is created,
whether or not it holds a pointer of a side service. `time` is when the drive
is saved; `data` has the same fields as
`com.twake.drive.sharing.drive.state.v1` (`sharing_id`, `instance`, `name`,
`file_ids`, `root_type`, `members`, `org_drive`, `at`), with every member: the
member limit is kept when a member is added, so the list stays under it. When the drive stops being active for everyone (revoked by its owner,
removed with its organization, or left by its last recipient), once, whether
its document is deleted afterwards or kept, it publishes
`com.twake.drive.sharing.drive.removed.v1`, with `data` `sharing_id`,
`instance`, `at` and `reason`: the member events do not tell it for a drive
without ready members. `reason` is `trashed` when the drive stops because its
root went to the trash or was destroyed, and `revoked` when its root stays in
place with its owner: a service keeps its space for the owner then, and trashes
it only on `trashed`. When the root of a revoked drive goes to the trash later,
`drive.removed` is published again with `reason: trashed`. When the root folder
or file of a removed drive is destroyed (purged from the trash by the owner or
after `fs.auto_clean_trashed_after`, or destroyed directly), it publishes
`com.twake.drive.sharing.drive.destroyed.v1` once, with `data` `sharing_id`,
`instance` and `at`: a service that trashes its space at removal deletes it for
good then. When the root folder or file of a removed drive comes back from the
trash, it publishes `com.twake.drive.sharing.drive.restored.v1`, with the same
`data`: the drive stays revoked and the root is a plain one, but a service
that trashed its space takes it back. If that restored root goes back to the
trash, `drive.removed` is published again with `reason: trashed`. Each move of
the root to the trash or out of it is told once, for every drive kept on that
root. Only the root itself is followed, not the trash of a parent folder. When
an active drive is renamed (its root, by the owner or a member who can write,
or the description of the sharing), the owner's instance publishes
`com.twake.drive.sharing.drive.renamed.v1` once per change, with `data`
`sharing_id`, `instance`, `name` and `at`. A blank name is not published. These lifecycle events leave through several
workers, so two events close in time may arrive in the other order (a
`drive.removed` right before a `drive.destroyed`, for instance): a consumer
orders them by `at`, and treats `drive.destroyed` as final. The member events (`added`, `updated`, `removed`) are then
published for every shared drive, whether or not it holds a pointer, and
`drive.sharing.describe` is answered for any drive the instance owns, for any
configured sender.

These events go to every reader of `activity`, Docs included, with the name of
every shared drive and the e-mails of its ready members. That is accepted: the
readers are platform services behind the authentication of RabbitMQ.

A created event that is lost (the job cannot be pushed, or the broker stays
away longer than the retries of the publication) is not sent again. The
service does not know that drive, so it cannot describe it: it learns of it at
the next member event of the drive, which carries `sharing_id` and `instance`,
and can then send `drive.sharing.describe`. A lost `drive.removed` cannot be
recovered: `drive.sharing.describe` does not answer for a deleted drive. A retry
of a day when the broker is away is a separate change,
linagora/cozy-stack#5753, that this branch does not include.

Limits of `drive.destroyed`: a drive revoked or left with its folder in place is
only told destroyed if that folder is destroyed later, possibly never. A drive
removed while the switch was off is never told destroyed, and neither are the
drives of a deleted instance.

The publisher selects the instance context's RabbitMQ node, falling back
to `default` if no exact match exists. Restrict who can publish and consume
on the broker: neither `source` nor `twakeorg` authenticates a sender.
A publish that fails retries after 10, 20, 40 and 80 s, in memory. From the
first failure, an `@in` trigger, which survives a restart, holds a later
retry: after 5 minutes, then twice longer each time up to 15 minutes, for 24
hours from the first failure, then the event is given up and logged. A try
that sends the event deletes the trigger. No queue bound to the event, or no
RabbitMQ for the context, stops the retries at once. Retries reuse the event ID but can reorder events. `time` uses the file's
write time or, if missing, the capture time. Clocks can differ across nodes;
check current state rather than treating timestamps as proof of order.

#### Commands sent by the service

The service publishes plain JSON on `drive`. Stack defines the queue name
`stack.drive.pointers` and both routing keys in
[command.go](../model/pointer/command.go). A broker confirmation is not a
result from Stack.

Stack consumes the queue only with `pointers.commands: true` in its
configuration, and applies for now the personal commands of a document
(`ensure`, `trash`, `restore` and `remove`, without `fileId`, `dirId`,
`scope: "drive"`, `member`, `fallback` or `proof`), the personal `sync`,
the drive commands, the creations asked from Drive (an `ensure` with
`dirId` and `proof`), the commands of one file and
`drive.sharing.describe`. The commands of one file name a `fileId`, without
`trashed`, `scope`, `member`, `fallback` or `proof`: an `ensure` without
`dirId` gives the file a name and a role, with or without `onlyIfExists`
(it never creates a file), an `ensure` with `dirId` and `refusedDirId`,
without `onlyIfExists`, puts it back in that folder (nothing when the
folder is gone, in the trash or in no known place, or when the file is no
longer in `refusedDirId`: it moved on since the move refused), a `trash`
or a `remove` applies to that file alone, with no tombstone, and a
`restore` takes it out of the trash where a `restore` without `fileId`
would put it. They apply to a file personal or in a drive the instance
owns, and are refused when it holds another document. A move back without
`refusedDirId` is refused alone: the other items of its batch are applied,
then the batch goes to the dead letters. `refusedDirId` tells a later move
apart only when it put the pointer in another folder: moved into a drive,
refused, then moved out and into that drive again before the refusal
arrives, the pointer goes back to the folder of the first move. On a copy
waiting for its own document, only the
`ensure` of another document without `dirId`, and the `trash` or the
`remove` under the document copied, apply. Docs makes a new document for
each copy, so the only pointer of it that can come first is the personal
one Stack makes when the `ensure` of the new document comes before the
take-in, under the first ID drawn from the document. That one is removed
for the copy when no route wrote it since (empty, without versions), or
when it is in the trash; renamed or moved by the person (into the drive of
the copy too), it stays and the take-in changes nothing. A pointer of the new document from before the
copy, where the copy is (anywhere in the personal space, or in the drive
of the copy), refuses the take-in. The `ensure` with a
`dirId` and without `fileId` or `proof` writes back a pointer moved to
another instance: Stack keeps for a day the folder a pointer of the
document left, writes it back there once, for a command read after the
move, and refuses any other folder. A live pointer of the document already
there (anywhere in the drive of the folder, or in the personal space) is
kept alone. Stack applies these commands first in a batch: when one is
refused, a `remove` of a `fileId` of the same document in the batch is
refused too, and the pointer stays on the instance it arrived on. The
service sends the `remove` and its move back together, in one batch: Stack
applies a `remove` sent alone, which takes the pointer out of both
instances. A side service that splits its commands into batches never
splits that pair, nor sends the `remove` when it drops the move back.

Deploy the side services that send `refusedDirId` before the Stack that
requires it.

- Stack finds the one ready webapp whose manifest lists the batch `mime` in
  its `pointers` field. The pointer goes to the folder that the
  `magic_folder` of this manifest names, checked again right before the
  write. The batch `folder` is optional and never read.
- `pointers.senders` names who may send: each side service by its RabbitMQ
  user, with the `app` its batches carry and the mime types it may write.
  The service sets that user as the AMQP `user-id` of each message, which
  the broker checks against the user of the connection. A message without
  it, from another user, or with another `app` or mime type goes to the
  dead letter queue. Stack writes that `app` in the `cozyMetadata` of the
  pointers, where the service recognizes its own writes (`written_by`).
  Give each user write permission on the `drive` exchange for the routing
  keys of the pointers only (topic permissions), and replay a dead letter
  as the same user, since it keeps its `user-id`.
- Under a lock per instance, Stack looks for a file with the protected
  `pointer` identity of the document in the personal space of the instance,
  wherever the person moved it, in the trash when it comes from there, or in
  no known place. A pointer of a shared drive, in the trash or not, is not
  the personal one, and no personal command touches it, but a live pointer
  in a drive the instance owns stands for it: no personal one is created
  next to it. A file whose last
  applied command is newer than the `asOf` of the command is left alone.
- `ensure` creates the pointer when there is none, unless `onlyIfExists` or
  `trashed: true`, with the `name` (suffixed when taken in the folder),
  `role` and `asOf` of the command, under a file ID drawn from the
  document, so two writers commit one file. Otherwise it gives back its
  empty content to a pointer an interrupted creation left without storage,
  renames the pointer (the
  name follows the title in the app; a suffixed name of the same title
  stays), writes its `role` and `asOf`, and puts it in or out of the trash
  as `trashed` says, unless a person did it in Drive after `asOf`. A
  pointer whose restore folder is in a shared drive now is restored to the
  `magic_folder`, never into the drive.
- `trash` and `restore` move the pointer to the trash and back, and write
  their `asOf` even when it is already there. `remove` destroys every empty
  personal pointer of the document, the trash included; a pointer given a
  content keeps it and only loses its identity. The move route does not
  date the file: a `remove` read before a pointer is moved out of a drive,
  and delivered after, destroys the moved pointer. The document is not
  touched.
- The same command delivered again writes nothing.
- A `remove` leaves a tombstone with its `asOf`: an `ensure` read before it
  and delivered after it creates nothing.
- `sync` ensures each `wanted` pointer, removes a second file of the same
  document (the one out of the trash, then the first made, stays) and every
  personal pointer not wanted. It leaves a pointer a person changed since
  `asOf`, or that a newer command wrote, and a pointer in no known place.
  It also leaves a pointer under the root of a drive of the instance that
  ended less than two days before `asOf`: the side service learns the end
  at its night pass, and gives the documents back to the owner then.
  An empty `wanted` is a person without any document: all their personal
  pointers go. When no step failed for a reason that
  may pass, it records its `asOf` as the mark of the instance and mime type
  and drops the older tombstones, in `io.cozy.pointers.syncs`, which only
  Stack reads and writes. Any personal command read before the mark changes
  nothing.
- With `scope: "drive"`, an `ensure` with `onlyIfExists` (a rename or a
  role), a `trash`, a `restore` or a `remove` applies to every pointer of
  the document in the shared drives the instance owns; a `restore` to those
  in the trash that went there from such a drive, and a `remove` to those
  too. Where a trashed file went to the trash from is the trace the stack
  writes in its `trashed_from` (or the one of the folder trashed with it)
  when it puts it there: `personal`, or `drive:` and the drives that held
  it. A file trashed without that trace (before it existed, or by a
  synchronized sharing) is in no known place, and no command touches it.
  A drive `restore` older than the trash of the folder of the pointer
  changes nothing. The root of a single-file drive is a drive pointer;
  trashing it revokes the drive, which is accepted. A drive pointer is
  placed by a person: the stack never creates one from a drive command.
  The sync mark does not apply to them.
- An `ensure` with `dirId` and `proof` is a document a person created from
  that folder of Drive. Stack creates the pointer in the folder, when it is
  out of the trash and in the personal space of the instance or in a shared
  drive it owns, and publishes `com.twake.drive.file.created.v1`. With a
  `member` (the host of the instance of the person), the folder must be in
  a drive the member writes to (ready, not read-only). A folder that is
  gone, or a drive that refuses the member, sends the pointer to the
  `magic_folder` of the app on the `fallback` instance; without a
  `fallback`, a folder that is gone sends it to the `magic_folder` of the
  app on the instance when no `member` is named, and the item goes to the
  dead letters otherwise (the folder of the app of the owner is not the
  member's), as for a refused member. A personal folder shared by a
  sharing or a link counts as gone. A
  pointer this command wrote before, in the drive, the personal space or
  on the fallback instance, is not written again, whatever the rights are
  now. A personal pointer is not created by a command read before the last
  sync of its instance.
- `drive.sharing.describe` from a sender publishes
  `com.twake.drive.sharing.drive.state.v1` on `activity` for a shared drive
  the instance owns that holds a pointer of a mime type of that sender (any
  drive with `pointers.drive_events`):
  `sharing_id`, `instance`, `name`, `file_ids`, `root_type` (`directory`, or
  `file` for a file shared alone, as `drive_root_type` of the sharing), `members` (`member`,
  `read_only`, `status`, and `email` for the owner and the ready members
  only), `org_drive` and `at`, taken before the read. `org_drive` is true
  when the owner is the instance of an organization (its slug is its
  organization ID), whose drive has no owner among its members, and false
  for the drive of a person. A drive the instance owns and
  revoked gets that event with `ended: true`, no member and no file: `at` is
  the time of the read for a drive kept revoked, and the time it ended for a
  drive deleted since. The ended drive of a person also has `owner`, shaped
  as a member (`member`, `email`, `read_only: false`, `status: "owner"`),
  out of `members`: she keeps the documents that were in the drive. An
  organization drive has no `owner`. Before it deletes a drive it revoked,
  the owner keeps that time in `io.cozy.pointers.syncs`, and the deletion
  fails without it.
  A service that applies the empty list at `at` takes the documents of the
  drive from its members, and a state read later, of a drive given again,
  is newer. Another instance, a blocked, moved or deleted one, an unknown
  sharing (a drive deleted before the owner kept that time included), a
  drive the instance does not own or an active drive without a pointer of
  the sender (unless `pointers.drive_events` is on) goes to the dead
  letters, and publishes nothing.
  The member list is always complete. Only entries included in the event
  count toward the owner's `max_members_per_sharing` (default 90). Set
  overrides as a decimal in the owner's context, e.g. `max_members_per_sharing: 100.0`.
  If the limit is nonpositive or the list would exceed it, Stack sends the
  request to the dead-letter queue without publishing a state. Send the
  request again after correcting the limit or membership. An ended drive
  lists no member: the limit never stops its state.
- A batch with another command or form goes to the dead letter queue
  before any write. So does a batch with an unknown instance, a mime type
  that no installed webapp (or more than one) declares, or a manifest
  without a valid `magic_folder`, once its other items are applied:
  replaying it does not create them twice. Any other failure sends the
  batch back to the queue after 1, 2, 4, 8 then 16 s: with a delivery limit
  of 5, an outage of about half a minute dead-letters it. A dead letter holds
  the titles of the documents, and Stack logs no title: bound the dead letter
  queue with a broker policy (`message-ttl`, `max-length`), as the queue
  settings of Stack carry no arguments.
- Stack applies up to `pointers.workers` instances of a batch at once (1 by
  default), and the items of one instance one by one, in the order of the
  batch. When an instance cannot be read, other than unknown, Stack cannot
  tell which items name the same instance: it applies the whole batch one item
  at a time, in order. In a load test with 8 workers, a document shared with
  100 people got its 100 pointers in 7.5 s instead of 16.8 s, and CouchDB
  used about 70 % more memory (850 MB to 1440 MB): raise it with CouchDB
  sized for that. Stack reads it when its RabbitMQ service starts, so a
  change needs a restart.

- `drive.pointer.batch`: `app`, `mime`, `folder` and `items`. Stack's parser
  accepts 1 to 200 items. Each item names an `instance`, an operation
  (`op`) and `asOf`, when the service read the state it is sending.
  - `ensure`, `remove`, `trash` and `restore` name an `externalId`. A
    `fileId` targets a particular file. Without one, `scope: "drive"`
    selects shared drives owned by the instance. An `ensure` can carry
    `name`, `role`, `dirId`, `member`, `fallback` (`instance`, `folder`),
    `proof`, `onlyIfExists` and `trashed`.
  - `sync` sends the desired personal set (`scope: "personal"`, `wanted`).
    Each entry has `externalId`, `name` and optionally `role`,
    `onlyIfExists` and `trashed`. This is not a list of changes.
- `drive.sharing.describe`: `instance` (the drive owner) and `sharing_id`.
  The service expects a drive state event, not an inline reply.

#### Events the service reads but Stack does not publish here

These are also bindings on `activity`. The fields below are in `data`.

- **Other file changes**: the moves Stack does not tell yet (to another
  stack).
- **Refusal** (`com.twake.drive.pointer.refused.v1`). The service reads
  `app`, `mime`, `reason` and a `command` object with `op`, `instance`,
  `external_id`, `as_of` and optional `id`, `file_id` and `scope`. Only
  `reason: "stale"` for its own app and MIME type triggers a delayed
  reread of Docs. The service can then reconcile the document on that
  instance rather than replay the old command. It limits repeats in
  memory per replica.

Silence is not success. These messages do not provide per-attempt results,
an `expectedRev` check, durable pending operations or guaranteed recovery.
See [ADR 012](adr/012-adr-external-document-pointers.md) for the proposal.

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
- `b2b.member.updated` on the `b2b` exchange → changes the email of the instance of a member when the directory changes her mail, see below.
- `banner.materialize` and `banner.clear` on the `platform` exchange → materializes or clears a platform banner, see [Banners](banners.md).
- every message of the `twake:contacts:common` fanout exchange → writes a contact, see below.
- `drive.org_drive.ensure` on the `drive` exchange → creates or updates a shared drive on an organization instance, see below.
- `com.twake.quota.pool.changed.v1` and `com.twake.quota.member.changed.v1` on the `quota` exchange → keeps the latest Twake Quota states on the instances, see below.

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

#### Email of a member

The directory publishes `b2b.member.updated` on the `b2b` exchange when a
member changes, and sets `previousEmail` when her mail changes:

```json
{
  "uuid": "string",
  "email": "new@example.com",
  "previousEmail": "old@example.com",
  "workspaceUrl": "https://alice.example.com",
  "timestamp": "2026-12-30T10:00:00.000Z"
}
```

- A message without `previousEmail`, without `email`, or with the same
  address in both (case ignored) is acknowledged with no effect, before any
  instance is looked for: an ordinary update of a member never waits. So is
  a new email without `workspaceUrl`, which the directory leaves out until
  the instance of the member is provisioned, with a log line.
- The instance is the host of `workspaceUrl`. When it is not on this stack,
  the message goes back to the queue, until its delivery limit, with the
  wait below: an instance that will never exist holds the queue about
  fifteen seconds. An
  organization instance keeps no email: the message is acknowledged with no
  effect.
- The instance keeps the `timestamp` of the change it last applied, saved
  with its email. An older change is dropped, so two changes received out
  of order end on the last one. `previousEmail` is not compared with the
  email of the instance: the order comes from the dates alone.
- The settings keep the email with its case, the instance email is
  lowercased.
- The new email goes to the cloudery, as a change made in the settings.
  A failure there is logged and does not stop the change.
- An email held by another instance is not written: the message goes back
  to the queue, as that instance may be changing its own, and the log names
  both domains.
- A message that fails for a reason that may pass goes back to the queue
  after 1, 2, 4, 8 then 16 s, after its delivery count: with a delivery
  limit of 5, an email released about half a minute later is still given.
  The other messages of the queue wait meanwhile. Two members who swap
  their emails stay dead letters: each waits for the other, and the change
  is made by hand from the dead letter queue.
- A `timestamp` that does not read, or more than 5 minutes ahead of the
  clock of the stack, is malformed and goes to the dead letter queue.
  Saved, a date far ahead would drop every later change.
- `user.created` sets the email too, from `internalEmail`. Its `timestamp`
  (epoch milliseconds) goes through the same check: a `user.created` not
  newer than the change the instance holds, or without a date, leaves the
  email as it is. A `timestamp` more than 5 minutes ahead counts as no
  date. The saved date never goes back.
- An admin change through `PATCH /instances/:domain` has no date of the
  directory. A directory message older than it, and newer than the last
  change of the directory, still applies: the directory gives the email of
  its members.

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

#### Twake Quota states

Twake Quota ([ADR 076](https://github.com/linagora/twake-adr/pull/8)) sums the
storage of an organization across the apps, and publishes the state of its
pool and of each member on the `quota` exchange, as CloudEvents in structured
JSON mode with the type as routing key. The Stack reads them from
`stack.quota.states`, bound to `com.twake.quota.pool.changed.v1` and
`com.twake.quota.member.changed.v1`:

```json
{
  "specversion": "1.0",
  "type": "com.twake.quota.member.changed.v1",
  "source": "twake://quota",
  "id": "0b7c2c1e-5f0e-4a5e-9a39-3f1d2b6c7a10",
  "time": "2026-11-17T10:00:05Z",
  "twakeorg": "acme123",
  "datacontenttype": "application/json",
  "data": {
    "member": {
      "organizationId": "acme123",
      "internalEmail": "alice@acme.com",
      "workplaceFqdn": "alice.acme.twake.app"
    },
    "limitBytes": 32212254720,
    "usedBytes": 473956352,
    "usedBytesByApp": { "drive": 461373440, "mail": 12582912 },
    "level": "ok",
    "version": 7
  }
}
```

- A pool state goes on every instance whose `org_id` is
  `data.pool.organizationId`, the organization instance included. A member
  state goes on the instance of `data.member.workplaceFqdn`; a member without
  an instance here is ignored, and so is one whose `data.member.organizationId`
  is not the `org_id` of that instance, with a warning.
- The instance document keeps the latest levels and limits in
  `quota_states`, `limit` left out without a limit. The usage is not kept
  there, since it moves with every report: the member's usage goes in the
  `io.cozy.settings.personal-usage` document of their `io.cozy.settings`
  database, and the usage of the pool is not kept.

  ```json
  "quota_states": {
    "pool": { "level": "critical", "limit": 966367641600, "version": 42 },
    "member": { "level": "ok", "limit": 32212254720, "version": 7 }
  }
  ```

- A state whose `version` is not above the highest one handled for that
  pool or member, or the stored one, is dropped. One that changes nothing but
  the version does not rewrite the instance document. The highest versions
  handled are kept 30 days in the cache of the stacks: without them, the
  stored versions are the floor again.
- A state that is not JSON, with an unknown `level`, without a `version`, or
  a pool state without `organizationId`, goes to the dead letter queue at
  once.
- It is off by default, turned on per context by `quota_states.enabled`: the
  instances of the other contexts store nothing. Once the pool has a limit,
  the quota banner follows the states too, `quota.almost-full` while the
  pool is `critical` and `quota.exceeded` while the pool or the member is
  `exceeded`, unless the disk quota of the instance gives a higher one (see
  [Banners](banners.md)), and `GET /settings/personal-usage` returns the
  member's personal limit and usage across the apps (see
  [Settings](settings.md#get-settingspersonal-usage)).
- With `quota_states.refuse_writes` too, also off by default, the writes get
  the 413 of a full disk quota while the pool or the member is `exceeded`.
  The disk quota of the instance still applies.
- The shared files sent to the instance are refused then too. When the
  instance leaves `exceeded`, it asks the instances it shares with to send
  them again, as when its disk quota is raised. For a pool, each instance of
  the organization that leaves `exceeded` asks.
- A context turned on gets its states from the next ones Twake Quota
  publishes, or at once with `POST /organizations/:organizationId/states/republish`
  on Twake Quota. Turning it off brings back the disk quota at once for the
  writes, makes `GET /settings/personal-usage` answer 404, and brings back the
  banner of the disk quota at its next evaluation. The states stay on the
  instances: turned on again, a context follows them until the next ones, so
  ask for them again then too.
- The Stack consumes `stack.quota.states` even when no context sets
  `quota_states.enabled`, and acks the states unread then, so that turning
  every context off does not leave the queue growing with no consumer.
- The `quota` exchange is declared by each of its producers (ADR 076), so
  the Stack declares it on startup, with `declare_exchange: true`, before it
  binds `stack.quota.states`.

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
