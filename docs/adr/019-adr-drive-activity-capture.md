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
  write["upload, copy, new folder, new note, move between drives"] -- "Record" --> ev(("event"))
  read["open, download, note change, Office save"] -- "Record" --> ev
  ev --> c1["notifications (ADR 016)"]
  ev --> c2["shared drive digest (ADR 010)"]
  ev --> c3["Drive events (PR 5362)"]
```

The fields of the event, the capture points and the consumers are listed in the [implementation notes](019-drive-activity-capture-implementation.md).

### 1. One event

- An event is one action: who did what, to which item, through what.
- It has four parts, and no name with dots:
  - the action: `created` and `updated` in this version, `opened` and `downloaded` with the reads. Another word, such as `moved` or `trashed`, comes with the consumer that needs it;
  - the item, a file or a folder, with what its document already says of it: its type, its MIME type, its class;
  - the actor, as the request resolves it (`middlewares.ResolveRequestActor`);
  - what the action went through: a sharing, shared drives included, or a public link. It is empty when the owner of the instance acts with their own token.
- There is no action per kind of item. A note edited is `updated` on a file whose MIME type is the one of a note.
- It holds nothing made for one consumer. The names with dots, such as a CloudEvent type or the key of a mail preference, belong to what a consumer sends out, and are defined with that consumer.

### 2. One way in

- Every event comes from one function, `Record`, that a route calls once its action has succeeded, where the person who acts is known. The helpers of `web/middlewares` take the person, and the sharing or the link, from the request.
- The route knows the action: an upload creates a file, or replaces its content. The same content sent again gives no event.
- What no route of a person writes, such as a job, an import or the replication, gives no event: the notifications, the only consumer of the first version, would drop an event with no actor.
- Two cases are not supported: the synchronized shares, where each member has their own copy, and the move of an instance to another stack.
- The save of a note does not say who edited it: `Record` is called at each change, where the person is known. The one of an Office document does not either: the editing session keeps the people who opened it with the right to write, and each save gives one event for each of them.
- `Record` gives the event to the consumers in the request, with no queue. Each consumer does one cheap write (Redis or memory), never fails the request, and logs its own errors, as `driveactivity.Count` does today.

### 3. A folder is one event

- An action on a folder is one event about that folder, whatever it holds. Moving or trashing a folder of 200,000 files writes many documents, but only the folder changes its place: the others give no event. In the first version, a folder moved inside a drive or trashed gives none either, as `moved` and `trashed` are not captured.
- A move to the drive of another instance is not a move for the stack: it creates the tree again on the destination and deletes the source. Each folder and file it creates in a shared drive is `created`, as in a copy. Between two stacks, the owner's stack only sees uploads, so both cases say the same thing.
- A move to another drive of the same instance is one `created` event, for the file or folder moved: what the folder holds stays in it.
- So a folder uploaded, copied or moved file by file is one event per file. A consumer that cannot take that many groups them itself (point 4).

### 4. Consumers add themselves

- The capture does not know its consumers: each one adds itself at startup, as workers do with `job.AddWorker`. A new consumer changes neither the capture nor the routes.
- A consumer says which events it wants, from the event alone, and receives only those. It keeps its own filter, flag, settings and output. The notifications leave out what the owner does, the Drive events do not.
- A consumer that groups events keeps its own window, and bounds it: the digest counts per member and folder, the mails per person and item, the Drive events group the updates of a file. One window for all would change what each of them sends.
- An event that no consumer wants costs no write in Redis or in CouchDB.

### 5. What is stored, and how events leave the stack

- The capture stores no event. A consumer that needs the past stores what it needs, as the journal of ADR 016 does. There is no log of every event.
- Other services get the events as CloudEvents on RabbitMQ, published by a consumer. The stack builds no webhook and no other bus.

### 6. Best effort

- The capture promises no delivery. An event is lost when the stack stops between the action and the capture, or when a consumer fails its write. Nothing waits in memory, so a restart of the stack loses nothing more.
- After that, each consumer says what it guarantees. One that publishes on RabbitMQ sets a retry delay that outlasts a restart of the broker, as the drive usage reports do, and gives its messages stable ids: a message published again is published twice, and only its receiver can drop it.

### 7. What is not an event of this model

- The drive usage reported to Twake Quota: it is a measure computed from the VFS, which the daily report repairs.
- The pointer events of #5464: they keep two systems in step, and ADR 077 moves them to the `integrations` exchange.
- The messages the stack consumes, such as the quota states or the commands on organization drives.

## Consequences

- A route has one call for the capture, whatever the number of consumers. A new consumer adds itself, with no new hook in the routes.
- An action added later, such as `moved` or `trashed`, needs a call in its routes, not one per feature.
- A route that forgets the call gives no event, and nothing else tells. So the implementation notes list the write routes and say for each one which event it gives, and each route that gives one has a test.
- An event is lost when the request fails between the write and the call, so the call comes right after the write.
- A folder of 200,000 files copied or moved to the drive of another instance is 200,000 events, each one a write of each consumer that wants it, in the request that copies or moves. The consumers group them.
- A slow consumer slows the write routes: a consumer that needs more than one cheap write hands the rest to a job.
- A consumer's window has a cost of its own: the trigger and the job of its flush, about five writes in CouchDB per window.
- The capture needs no Redis. The consumers that group in Redis do, as the digest today.
- The digest and the Drive events keep their own capture in this version (see "What this version leaves as is").
- The public link events and the recents keep their own hooks (see "What this version leaves as is").

## Alternatives

- **One window for all the consumers**, before they see the events. It was the first version of this ADR. The digest counts per member and folder, the mails per person and item, and the Drive events publish each file: one window would change what each sends, share one limit between them, and make a consumer that fails hold back the others.
- **A hook on the writes**, in the CouchDB layer (`couchdb.AddHook`) or in the VFS, with a mark on the document that says who acts. It sees the writes that no route reports, but a write that nobody marked gives no event: the jobs, the imports and the replication are out. Each route has to set the mark by hand, as it has to call `Record`, and the hook adds a field in memory on every file and folder, and code that runs while the VFS holds its lock.
- **A journal first.** Every event is written in CouchDB on its instance, and the consumers read it with a cursor. It allows a replay, but it costs one document per event, syncs included, a relay job, checkpoints and a purge. No consumer needs to read the past today, except the mails of ADR 016, which keep their own journal. To revisit when a consumer needs a cursor: ADR 075 has it as an open question.
- **The broker first.** Everything is published on RabbitMQ, and the stack's own consumers read queues. The mails and the reports would then need RabbitMQ, which the stack does not require, and the reads of every person would cross a bus shared by all the apps.
- **The writes only, without the person who acts.** See the context: no actor, no reads, and writes nobody made.
- **The changes feed of `io.cozy.files`.** It has the limits of the writes alone, and it also loses the old document.

## What this version leaves as is

- **The digest and the Drive events.** As consumers, they would see writes that their routes miss today: copies, new notes, note and Office saves, moves between drives. An event does not tell an upload from a copy, so they could not send exactly what they send today. They keep their own capture, and each one moves to this one in a pull request of its own, which owns that change.
- **Bursts.** The capture does not bound them: the sync of a desktop client gives one event per file, as an upload of many files does. Each consumer bounds its own window (point 4).
- **The public link events and the recents.** The per-link report counts a download when its link is prepared and keeps the IP, and the recents are written on the instance of the person who acts. As consumers, both would change what they do on master, so they keep their own hooks.
