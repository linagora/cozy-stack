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
| Sharing activity mails ([ADR 016](016-adr-drive-notifications.md), proposed) | request handlers, replication | a journal, then mails |

What it costs:

- A route carries one hook per feature. The overwrite of a file in a shared drive has two today (recents, digest), and #5362 and ADR 016 each add one.
- Each feature lists the routes it hooks, and a list leaks. The stack has no service layer for files: 88 calls write to the VFS, from 17 packages. #5362 hooks three routes and the Office callback, and says itself that renames, moves, folders moved to the trash, notes and the replication publish nothing.
- The VFS alone cannot replace the lists. It does not know who acts, an open or a download writes nothing, and it also writes for the replication, the imports and the metadata.
- The person who acts is named in four ways: an IP or a domain (public links), an email (digest), a `uuid` (#5362), a nickname and an email ([ADR 077 of twake-adr](https://github.com/linagora/twake-adr/pull/11)).
- Each feature decides alone what a bulk action is. In #5362, moving a folder of 200,000 files publishes nothing, and uploading it publishes 200,000 events.

What is already decided outside the stack: other services read CloudEvents on RabbitMQ ([ADR 067 of twake-adr](https://github.com/linagora/twake-adr/blob/main/adrs/adr-067.md)), and n8n goes through the webhook gateway ([ADR 075](https://github.com/linagora/twake-adr/pull/7)). This ADR is about what happens inside the stack, before an event leaves it.

## Decision

The activity of a drive is captured once, as one event, and the features that need it register as its consumers.

```mermaid
flowchart LR
  req["request handlers, replicator"] -- "mark who acts" --> vfs["VFS write"]
  vfs -- hook --> ev(("event"))
  read["open, download, note change, Office save"] -- Record --> ev
  ev --> win["bounded Redis window"]
  win -- "flush job" --> c1["notifications (ADR 016)"]
  win -- "flush job" --> c2["shared drive digest (ADR 010)"]
  win -- "flush job" --> c3["Drive events (PR 5362)"]
```

The events, the capture points and the consumers are listed in the [implementation notes](019-drive-activity-events-implementation.md).

### 1. One event

- An event says who did what, to which item, through which access: the personal drive, a sharing, a shared drive or a public link.
- It holds what the stack knows when the action happens: the actor as the request resolves it (`middlewares.ResolveRequestActor`), the file or folder, the access and a count.
- It holds nothing made for one consumer. Each consumer derives the identifier it publishes, such as the `uuid` or the nickname.

### 2. Two ways in

- **Writes** come from one hook under the VFS, called when a file or folder document is created or updated. The caller only marks who acts and through which access, on the document it writes. A write that nobody marked, such as the one of a job or an import, gives an event without an actor.
- **Reads, note changes and Office saves** come from one function, `Record`, called where the person is known: an open or a download writes nothing, and a note or an Office document is saved by a job or by the document server, not by the person. The hook skips these two saves.
- Both give the same event. No consumer has a hook of its own in a route.

### 3. A bounded window, where a folder is one event

- The events of an access are grouped in a Redis window before any consumer sees them, per actor, item and action, as [ADR 010](010-adr-drive-activity-digest.md) does for the digest.
- A window has a limit of entries. Past it, the counts are kept per actor and action, without the item: what one person or one sync does cannot decide the size of the window.
- An action on a folder is one event about that folder, whatever it holds. Moving, trashing or downloading a folder of 200,000 files is one event.
- Files created in the same folder by the same person in the same window are one entry, with a count and the names of the first ones.
- An event that no consumer wants is dropped before the window, so a context with every feature off pays nothing.

### 4. Consumers register

- A consumer registers with the capture, which imports none of them. It says which events it wants, and receives the events of each window from the flush job.
- A consumer keeps its own filter, flag, settings and output. The notifications leave out what the owner does, the Drive events do not.
- The flush job is tried again when a consumer fails, so a consumer gives its output an id made from the window and the entry: a second run writes or publishes nothing twice.

### 5. What is stored, and how events leave the stack

- The capture writes nothing in CouchDB. A consumer that needs the past stores what it needs, as the journal of ADR 016 does. There is no log of every event.
- Other services get the events as CloudEvents on RabbitMQ, published by a consumer. The stack builds no webhook and no other bus.

### 6. What is not an event of this model

- The drive usage reported to Twake Quota: it is a measure computed from the VFS, which the daily report repairs.
- The pointer events of #5464: they keep two systems in step, and ADR 077 moves them to the `integrations` exchange.
- The messages the stack consumes, such as the quota states or the commands on organization drives.

## Consequences

- A route has at most one call for the capture. A new consumer is a registration, not a new hook in every route.
- Moves, folders moved to the trash, copies and replicated changes are seen without a route to list.
- A folder of 200,000 files is one event when it is moved, and a bounded number of entries when it is uploaded.
- A consumer that wants one event per file gets counts without ids past the limit of the window. For the Drive events, n8n then has to list the folder: it changes what [ADR 075](https://github.com/linagora/twake-adr/pull/7) delivers.
- Without Redis there is no capture, as for the digest of ADR 010. #5362 publishes without Redis today.
- An event can be lost before its window is flushed: a Redis error, or a stack that stops between the action and the capture. Once the flush job runs, an event is handled at least once.
- The hook and the mark exist only in #5464, an open draft. The capture cannot be built before they are on master.
- The shared drive digest moves onto the capture, with the events it publishes unchanged.
- The public link events and the recents keep their own hooks for now (see "Open questions").

## Alternatives

- **A journal first.** Every event is written in CouchDB on its instance, and the consumers read it with a cursor. It allows a replay, but it costs one document per event, syncs included, a relay job, checkpoints and a purge. No consumer needs to read the past today, except the mails of ADR 016, which keep their own journal. To revisit when a consumer needs a cursor: ADR 075 has it as an open question.
- **The broker first.** Everything is published on RabbitMQ, and the stack's own consumers read queues. The mails and the reports would then need RabbitMQ, which the stack does not require, and the reads of every person would cross a bus shared by all the apps.
- **The capture in the callers only**, as #5362 and ADR 016 first proposed. See the 88 calls of the context.
- **The capture in the VFS only.** See the context: no actor, no reads, and writes nobody made.
- **The changes feed of `io.cozy.files`.** It has the limits of the VFS alone, and it also loses the old document.

## Open questions

1. Do the hook and the mark land with #5464, or in a small pull request of their own before it? To settle with its author.
2. The mark of #5464 names who acts. Can it also carry the access (the sharing or the link)?
3. What is the limit of a window? Proposal: 500 entries, the limit ADR 016 gives to a journal document.
4. Past the limit, do the Drive events publish a count without ids? To settle with the authors of #5362 and ADR 075.
5. When do the public link events and the recents become consumers? Proposal: not in the first version. The per-link report counts a download when its link is prepared and keeps the IP, and the recents are written on the instance of the person who acts: both would change what is on master.
