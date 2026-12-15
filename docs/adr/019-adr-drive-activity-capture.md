# ADR: One capture for the activity of Drive

## Status

Proposed

## Date

2026-12-15

## Context

Several features need to know what people do in a drive. Each one captures it in its own way:

| Feature | Captured in | Goes to |
|---|---|---|
| Public link events | request handlers (`web/publiclinkevents`) | `io.cozy.public_links.events`, the per-link report |
| Shared drive digest ([ADR 010](010-adr-drive-activity-digest.md)) | shared drive routes (`driveactivity.Count`) | the `activity` exchange, for TwakeSpace |
| Recents ([ADR 007](007-adr-server-side-recents.md)) | request handlers (`RecordActivity`, `recordEdit`) | `io.cozy.files.recents` |
| `sharing-file-changed` mail | the tracking of shared documents, the upload through a public link | a mail to the owner |
| Drive events ([linagora/cozy-stack#5362](https://github.com/linagora/cozy-stack/pull/5362), open) | request handlers | the `activity` exchange, for the webhook gateway |
| Pointer events ([linagora/cozy-stack#5464](https://github.com/linagora/cozy-stack/pull/5464), open) | a hook in the VFS | RabbitMQ, for a side service |
| Sharing activity mails ([ADR 016](016-adr-drive-notifications.md), proposed) | the capture of this ADR | a journal, then mails |

What it costs:

- A route carries one hook per feature. The overwrite of a file in a shared drive has two today (recents, digest), and #5362 adds one.
- Each feature lists the routes it hooks, and a list leaks. The stack has no service layer for files: 88 calls write to the VFS, from 17 packages. #5362 hooks three routes and the Office callback, and says itself that renames, moves, folders moved to the trash, notes and the replication publish nothing.
- The writes alone cannot replace the lists. A write does not say who acts, an open or a download writes nothing, and the stack also writes for the replication, the imports and the metadata.
- The person who acts is named in four ways: an IP or a domain (public links), an email (digest), a `uuid` (#5362), a nickname and an email ([ADR 077 of twake-adr](https://github.com/linagora/twake-adr/pull/11)).
- Each feature decides alone what a bulk action is. In #5362, moving a folder of 200,000 files publishes nothing.

What is already decided outside the stack: other services read CloudEvents on RabbitMQ ([ADR 067 of twake-adr](https://github.com/linagora/twake-adr/blob/main/adrs/adr-067.md)), and n8n goes through the webhook gateway ([ADR 075](https://github.com/linagora/twake-adr/pull/7)). This ADR is about what happens inside the stack, before an event leaves it.

## Decision

The activity of a drive is captured once, as one event, and the features that need it add themselves as its consumers.

```mermaid
flowchart LR
  req["request handlers, replicator"] -- "mark who acts" --> write["write of a file or folder document"]
  write -- "CouchDB hook" --> ev(("event"))
  read["open, download, note change, Office save"] -- "Record" --> ev
  ev --> c1["notifications (ADR 016)"]
  ev --> c2["shared drive digest (ADR 010)"]
  ev --> c3["Drive events (PR 5362)"]
```

The fields of the event, the capture points and the consumers are listed in the [implementation notes](019-drive-activity-capture-implementation.md).

### 1. One event

- An event is one action: who did what, to which item, through what.
- It has four parts, and no name with dots:
  - the action, one of six words: `created`, `updated`, `moved`, `trashed`, `opened`, `downloaded`;
  - the item, a file or a folder, with what its document already says of it: its type, its MIME type, its class;
  - the actor, as the request resolves it (`middlewares.ResolveRequestActor`);
  - what the action went through: the personal drive, a sharing, a shared drive or a public link.
- There is no action per kind of item. A note edited is `updated` on a file whose MIME type is the one of a note.
- It holds nothing made for one consumer. The names with dots, such as a CloudEvent type or the key of a mail preference, belong to what a consumer sends out, and are defined with that consumer.

### 2. Two ways in

- **Writes** come from the hook the CouchDB layer already has (`couchdb.AddHook`), which every write of a file or folder document reaches, the replicated ones included. The action is told from what changed between the old document and the new one.
- The caller only marks who acts and through what, on the document it writes. A write that nobody marked, such as the one of a job or an import, gives an event with no actor.
- **Reads, note changes and Office saves** come from one function, `Record`, called where the person is known: an open or a download writes nothing, and the save of a note or an Office document does not say who edited it. The hook skips these saves.
- The hook runs while the VFS holds its lock, so it does no I/O: it queues the event in memory, and the stack process gives it to the consumers afterwards.

### 3. A folder is one event

- An action on a folder is one event about that folder, whatever it holds. Moving or trashing a folder of 200,000 files writes many documents, but only the folder changes its place: the others give no event.
- A move between two drives is not a move for the stack: it creates the tree again on the destination and deletes the source. Its handler records one event for the folder, and marks the documents it copies so that the hook skips them.
- A folder uploaded file by file is one event per file. A consumer that cannot take that many groups them itself (point 4).

### 4. Consumers add themselves

- The capture does not know its consumers: each one adds itself at startup, as workers do with `job.AddWorker`. A new consumer changes neither the capture nor the routes.
- A consumer takes the events it wants and ignores the others. It keeps its own filter, flag, settings and output. The notifications leave out what the owner does, the Drive events do not.
- A consumer that groups events keeps its own window, and bounds it: the digest counts per member and folder, the mails per person and item, the Drive events group the updates of a file. One window for all would change what each of them sends.
- An event that no consumer wants costs no write, in Redis or in CouchDB.

### 5. What is stored, and how events leave the stack

- The capture stores no event. A consumer that needs the past stores what it needs, as the journal of ADR 016 does. There is no log of every event.
- Other services get the events as CloudEvents on RabbitMQ, published by a consumer. The stack builds no webhook and no other bus.

### 6. Best effort

- The capture promises no delivery. An event is lost when the stack stops between the action and the capture, or with events still queued in memory.
- After that, each consumer says what it guarantees. One that publishes on RabbitMQ sets a retry delay that outlasts a restart of the broker, as the drive usage reports do, and gives its messages stable ids: a message published again is published twice, and only its receiver can drop it.

### 7. What is not an event of this model

- The drive usage reported to Twake Quota: it is a measure computed from the VFS, which the daily report repairs.
- The pointer events of #5464: they keep two systems in step, and ADR 077 moves them to the `integrations` exchange.
- The messages the stack consumes, such as the quota states or the commands on organization drives.

## Consequences

- A route has at most one call for the capture. A new consumer adds itself, with no new hook in the routes.
- Moves, folders moved to the trash, copies and replicated changes are seen without a route to list.
- The mark is still set by each handler that writes. A route that forgets it gives an event without an actor, which a consumer that names people drops. So the capture pull request lists the write routes, says for each one whether it marks, and tests it.
- A folder of 200,000 files is one event when it is moved or trashed, in a drive or between two.
- The hook is called for every write of a file or folder document, the bulk ones included: once per sub-folder of a moved folder, once per file of a folder moved to the trash. It compares two documents and returns.
- A consumer's window has a cost of its own: the trigger and the job of its flush, about five writes in CouchDB per window.
- The capture needs no Redis. The consumers that group in Redis do, as the digest today.
- The hook is on master. Only the mark is missing: #5464, an open draft, has one.
- The digest and the Drive events keep their grouping and what they send. As consumers, they also see what their routes miss today: copies, new notes, note and Office saves, moves (see "Open questions").
- The public link events and the recents keep their own hooks for now (see "Open questions").

## Alternatives

- **One window for all the consumers**, before they see the events. It was the first version of this ADR. The digest counts per member and folder, the mails per person and item, and the Drive events publish each file: one window would change what each sends, share one limit between them, and make a consumer that fails hold back the others.
- **A new hook in the VFS**, in the indexer of `model/vfs`. The replication writes through its own indexer (`model/sharing/indexer.go`) and would not reach it. Both indexers end in the hook of the CouchDB layer.
- **A journal first.** Every event is written in CouchDB on its instance, and the consumers read it with a cursor. It allows a replay, but it costs one document per event, syncs included, a relay job, checkpoints and a purge. No consumer needs to read the past today, except the mails of ADR 016, which keep their own journal. To revisit when a consumer needs a cursor: ADR 075 has it as an open question.
- **The broker first.** Everything is published on RabbitMQ, and the stack's own consumers read queues. The mails and the reports would then need RabbitMQ, which the stack does not require, and the reads of every person would cross a bus shared by all the apps.
- **The capture in the callers only**, as #5362 does and as ADR 016 first proposed. See the 88 calls of the context.
- **The writes only, without a mark.** See the context: no actor, no reads, and writes nobody made.
- **The changes feed of `io.cozy.files`.** It has the limits of the writes alone, and it also loses the old document.

## Open questions

1. Does the mark land with #5464, or in a small pull request of its own before it? To settle with its author.
2. The mark of #5464 names who acts. Can it also say what the action went through?
3. As consumers, do the digest and the Drive events send the writes their routes miss today (copies, new notes, note and Office saves, moves)? To settle with TwakeSpace for the digest, and with the author of #5362.
4. A sync still gives the Drive events one event per file. How they bound it is for #5362 and ADR 075 to say.
5. What does the event of a move between two drives say when the copy stops halfway?
6. When do the public link events and the recents become consumers? Proposal: not in the first version. The per-link report counts a download when its link is prepared and keeps the IP, and the recents are written on the instance of the person who acts: both would change what is on master.
