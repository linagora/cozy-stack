# ADR: One changes feed for personal files and shared drives

## Status

Proposed

## Date

2026-12-07

## Context

A client that syncs files reads two kinds of changes feeds today:

- `GET /files/_changes` for the user's own `io.cozy.files`;
- `GET /sharings/drives/:id/_changes` for each shared drive, owned or received.

A drive feed always runs on the instance of the drive owner. On a recipient, the stack forwards the request with the drive token (`Credentials.DriveToken`): in-process when the owner is on the same stack, through a reverse proxy otherwise (`proxyWithLinkMutationGuard` in `web/sharings/drives.go`).

CouchDB cannot filter changes by drive: a file doc stores no path, and its drive follows from its `dir_id` ancestry. So a drive feed (`changesFeed` in `web/files/files.go`) reads the whole `_changes` of the owner's `io.cozy.files`, rebuilds the path of each file, and keeps the docs under the drive root (`SharedDriveChange`). Every other change of the owner, inside another drive or not, becomes a deleted entry (`couchdb.MakeChangeForDeletion`). The paths it returns are those of the owner's tree.

As a result:

- A client keeps one cursor per drive plus one for its own files. It lists the drives (`GET /sharings/drives`), polls each feed, and notices by itself the drives that appear or go away. Desktop calls `fetchChanges` on `/files/_changes`. The mobile apps replicate personal files with the PouchDB protocol on `/data/io.cozy.files`, and each drive with `sharedDriveReplicateAllDocs` in `cozy-pouch-link`.
- For N drives of one owner, the owner's database is read N times, and every unrelated change of that owner reaches the client N times as a deleted entry.

We want one request and one cursor that cover the user's own files and every drive they can open.

## Decision

### Endpoint

`GET /files/_changes?include_drives=true` returns the changes of the user's files and of all their shared drives.

- It takes the parameters of `GET /files/_changes` (`since`, `limit`, `include_docs`, `fields`, `include_file_path`, `skip_deleted`, `skip_trashed`) and keeps its response shape, `{last_seq, pending, results}`.
- The response adds `removed_drives` and `errors` (see below).
- Without `include_drives`, `GET /files/_changes` does not change: same results, raw CouchDB `last_seq`.

### Sources

The feed merges several sources:

- `self`: the user's `io.cozy.files`, read as today, with the same per-client filters. The content of the drives the user owns is already there, so these drives need no source of their own. An entry under the root of an owned drive gets its `driveId`. This source never makes up deleted entries.
- One source per received drive, read through the drive feed of its owner, in-process or over HTTP as the proxy does today. `client.FilesClient` gets a method for the drive `_changes`.

The shortcut of each received drive is a personal file, so it comes through `self`.

The exclusions of a Desktop client follow decision 7 of the Desktop ADR for shared drives ([cozy-labs/cozy-desktop#2535](https://github.com/cozy-labs/cozy-desktop/pull/2535)): they move to a doctype per OAuth client, which the stack applies to the changes feeds, drives included ([#5470](https://github.com/linagora/cozy-stack/issues/5470)). The unified feed applies them to every source.

### Cursor

`last_seq` is an opaque cursor: base64url of a JSON object holding the position of each source.

```json
{ "v": 1, "self": "<seq>", "drives": { "<sharing id>": "<seq>" } }
```

Clients store it and send it back as `since`, and never parse it. A `since` that is not a cursor is read as a raw sequence of `self`, with every drive starting from scratch: a client switches to the unified feed without syncing its own files again.

### Keys

IDs are unique within the database of one instance, not across instances: some are the same on every instance (`io.cozy.files.root-dir`, `io.cozy.files.trash-dir`, `io.cozy.files.shared-with-me-dir`, `io.cozy.files.no-longer-shared-dir`, `io.cozy.files.shared-drives-dir`), and a drive feed makes up a deleted entry for the owner's trash. A doc also keeps its `_id` when it moves between two drives of one owner, or into or out of a drive the user owns.

- Every entry of a received drive carries `driveOwner`, the instance URL of the owner, deleted entries included. Entries of `self` carry none.
- Clients key a doc by (`driveOwner`, `_id`), `self` standing for an absent `driveOwner`. A move within one owner's database is then an update of the same key, whose `driveId` changes, appears or goes away.
- The made-up deleted entries of the well-known IDs above are dropped.

### Deleted entries

- A deleted entry made up by a drive source carries the `driveId` of that drive. The client applies it only if it still holds the doc under that drive. So when a doc moves from drive A to drive B of one owner, the deleted entry from A never removes the doc that B brought, whatever the order of the two sources.
- A deleted entry without `driveId` (a doc gone from the owner's database) applies whatever the drive.
- A move between two instances is a copy on the destination followed by a deletion of the source (`moveFileSameStackCore` in `web/sharings/move.go`), on two sources read one after the other. A response can hold the deletion without the copy, which comes at the latest in the next call. So the client holds the deletions of a page until it has reached `pending` 0 with a call started after that page, calling once more if needed, and drops a held deletion when an entry for the same doc arrives meanwhile.

### Paths

The `path` of a drive entry, stored for directories and built for files with `include_file_path`, is located in the member's tree: the member's stack replaces the owner's path of the drive root with the place where the member's shortcut puts the drive. This is what decision 5 of the Desktop ADR expects, tracked in [#5359](https://github.com/linagora/cozy-stack/issues/5359). Owned drives come through `self`, whose paths are already in the user's tree.

### Drives that appear or go away

The stack lists the drives on each call (`sharing.ListDrives`) and compares them with the cursor:

- A drive missing from the cursor starts from scratch.
- A drive in the cursor but no longer listed (revoked, left) is named in `removed_drives` and dropped from the cursor. The client deletes its docs: the owner may no longer answer, so the stack cannot list them.

### Paging and failures

- `limit` is split between the sources, and `pending` is their sum. The client calls again while `pending` is above 0.
- When a drive owner does not answer, its position stays as it was in the cursor, `errors` lists the drive with the status, and the source adds nothing to `pending`, so the client does not loop on it. The other sources are returned.

### Phase 2: one read per owner

Phase 1 above reads the owner's database once per drive. Phase 2 reads it once per owner:

- The owner exposes `POST /sharings/drives/_changes`, whose body lists the drives with one token each (`{"drives": {"<sharing id>": "<token>"}}`). Each token is checked as the drive feed checks it today, so a token never opens more than its own drive. The route does one `PostChanges` under one VFS lock and matches each doc against every drive root of the body.
- A doc under nested drives comes once, with the most specific drive the member belongs to, as `preferredDrive` (`model/sharing/effective_access.go`) chooses. A doc that moves from drive A to drive B of the owner comes once with the `driveId` of B: same key, so the client updates it under B.
- A doc outside every drive of the body comes as a deleted entry without `driveId`: the member reads no drive of that owner where it is.
- The cursor then holds one position per owner instead of one per drive.
- A drive added for an owner already in the cursor catches up alone, with its own position, while the owner's read already matches docs against its root. Once its `pending` is 0, it joins the owner's read from the owner's position. That position is older, so the overlap replays changes the client has already seen. Replaying a revision the client already has changes nothing, and CouchDB feeds already deliver some changes twice. Sequences of a CouchDB cluster cannot be compared, so the drives cannot be merged by sequence.

### Flow

```mermaid
sequenceDiagram
  participant C as Client
  participant U as User's stack
  participant O as Owner's stack
  C->>U: GET /files/_changes?include_drives=true&since=<cursor>
  U->>U: decode cursor, ListDrives
  U->>U: self: _changes of io.cozy.files
  U->>O: drive feed (phase 1: per drive, phase 2: per owner)
  O-->>U: entries, last_seq
  U->>U: add driveId and driveOwner, rewrite paths, drop well-known deleted IDs, build cursor
  U-->>C: {last_seq: <cursor>, pending, results, removed_drives, errors}
```

## Consequences

- A client keeps one cursor and makes one call per page, for its own files and every drive.
- Clients need these changes before they use the unified feed:
  - `fetchChanges` in cozy-stack-client returns `removed_drives` and `errors`; it returns only `newLastSeq`, `pending` and `results` today (`packages/cozy-stack-client/src/FileCollection.js`, checked on the master of cozy-client, not on the `^57.2.0` that Desktop depends on).
  - Desktop keys remote docs by (`driveOwner`, `_id`) instead of `_id` alone (`byRemoteId` view in `core/pouch/index.js`), holds the deletions as above, and deletes the docs of the `removed_drives`.
  - The mobile apps read personal files with `fetchChanges` instead of the PouchDB protocol, as `cozy-pouch-link` already does for drives, and key docs the same way.
- Phase 1 changes nothing for the owner's instance: it still reads its database once per drive, and the unrelated deleted entries still come once per drive. Phase 2 brings both down to once per owner.
- Code: `changesFeed` in `web/files/files.go` splits computing the feed from writing the response, and its filter accepts several roots. The cursor and the merge go in `model/sharing`. `docs/files.md` documents the parameter.
- Delivery in three pull requests: the `changesFeed` split and the multi-root filter, then phase 1, then phase 2.

## Alternatives considered

- Keep one feed per drive, merged by the clients: this is the current state described above.
- A drive-only feed, `GET /sharings/drives/_changes`: the client would still poll its own files on the side. Personal files are the base of the feed, and clients already call `/files/_changes`.
- A journal of drive changes pushed by the owner into the recipient's database: drives keep the files on the owner only (`docs/shared-drives.md`), and this would add a write path on every change.
- A CouchDB filter or view per drive: a file doc stores no path, so CouchDB cannot tell which drive a doc belongs to.
- Keying drive docs by (`driveId`, `_id`): a move between two drives of one owner, or into or out of an owned drive, would show up as a new doc, with no word on the old key.

## Open questions

- Nested drives: one entry with the most specific drive (proposed above), or one entry per drive?
- The name of the parameter, `include_drives`.
- Whether `GET /data/io.cozy.files/_changes` should follow.
- Realtime: a client reads one feed but still needs one websocket per drive (`GET /sharings/drives/:id/realtime`) to know when to read it again. One subscription covering its own files and every drive would match the feed; the per-drive relay of `web/sharings/realtime.go` shows how the stack forwards the events of one drive.
