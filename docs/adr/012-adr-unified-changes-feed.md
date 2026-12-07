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
- The response adds `errors` (see below).
- Without `include_drives`, `GET /files/_changes` does not change: same results, raw CouchDB `last_seq`.

### Sources

The feed merges several sources:

- `self`: the user's `io.cozy.files`, read as today, with the same per-client filters. The content of the drives the user owns is already there, so these drives need no source of their own. Their entries carry no `driveId`: they are docs of the user's own tree, and tagging them would need the path of every entry of `self`. This source never makes up deleted entries.
- One source per received drive, read through the drive feed of its owner, in-process or over HTTP as the proxy does today. `client.FilesClient` gets a method for the drive `_changes`.

The shortcut of each received drive is a personal file, so it comes through `self`.

The exclusions of a Desktop client follow decision 7 of the Desktop ADR for shared drives ([cozy-labs/cozy-desktop#2535](https://github.com/cozy-labs/cozy-desktop/pull/2535)): they move to a doctype per OAuth client, which the stack applies to the changes feeds, drives included ([#5470](https://github.com/linagora/cozy-stack/issues/5470)). The unified feed applies them to every source.

### Cursor

`last_seq` is an opaque cursor: base64url of a JSON object holding the position of each source, and for each drive the instance URL of its owner at that position.

```json
{ "v": 1, "self": "<seq>", "drives": { "<sharing id>": { "seq": "<seq>", "owner": "<url>" } } }
```

Clients store it and send it back as `since`, and never parse it. A `since` that is not a cursor is read as a raw sequence of `self`, with every drive starting from scratch: a client switches to the unified feed without syncing its own files again.

### Keys

Clients key a doc by its `_id` alone, personal docs and drive docs alike.

- File and directory IDs are unique across the instances of the stack, as [ADR 007](007-adr-server-side-recents.md) already states and relies on.
- The exceptions are the well-known IDs that every instance has (`io.cozy.files.root-dir`, `io.cozy.files.trash-dir`, `io.cozy.files.shared-with-me-dir`, `io.cozy.files.no-longer-shared-dir`, `io.cozy.files.shared-drives-dir`). A drive never holds these docs, but a drive feed makes up a deleted entry for the owner's trash: the made-up deleted entries of these IDs are dropped.
- A doc keeps its `_id` when it moves between two drives of one owner, or when the owner's instance moves: the import keeps the IDs and resets the revisions (`model/move/importer.go`). Each of these is an update of the same key; a move between drives changes its `driveId`.
- An identifier of the owner in the key would not survive an instance move: the URL of the owner changes (`ChangeOwnerAddress` in `model/sharing/oauth.go`), and no other identifier of the owner is known to the member.

### Deleted entries

- A deleted entry made up by a drive source carries the `driveId` of that drive. The client applies it only if it still holds the doc under that drive. When a doc moves from drive A to drive B of one owner and the entry from B comes first, the deleted entry from A is ignored. When the deleted entry from A comes first, the holding rule below keeps it until the entry from B arrives and drops it.
- A deleted entry without `driveId` (a doc gone from the owner's database) applies whatever the drive.
- A drive feed (`SharedDriveChange`) makes up no deleted entry for a doc at its first revision (`_rev` starting with `1-`): a doc just created was never in a drive. This drops the creations of the owner outside the drive, uploads included, from the per-drive feeds too. The import of a moved instance resets every revision to `1-`, but a drive whose owner moved starts from scratch anyway (see below).
- A move between two instances is a copy on the destination followed by a deletion of the source, on two sources that are not read at the same instant: `moveFileSameStackCore`, `moveFileBetweenSharedDrives`, `moveFileToSharedDriveCore` and `moveFileFromSharedDriveCore` in `web/sharings/move.go` all work this way. A response can hold the deletion without the copy, which comes at the latest in the next call. So the client holds the deletions of a page until it has reached `pending` 0 with a call started after that page, calling once more if needed, and drops a held deletion when an entry for the same doc arrives meanwhile.
- The holding rule gives no guarantee while a source is listed in `errors`: that source adds nothing to `pending`, so if it holds the copy of a move, the client applies the deletion and gets the doc back as a new one once the owner answers. This is rare, and costs one download.

### Paths

The `path` of a drive entry, stored for directories and built for files with `include_file_path`, is located in the member's tree: the member's stack replaces the owner's path of the drive root with the place where the member's shortcut puts the drive. This is what decision 5 of the Desktop ADR expects, tracked in [#5359](https://github.com/linagora/cozy-stack/issues/5359). Owned drives come through `self`, whose paths are already in the user's tree.

### Drives that appear or go away

The stack lists the drives on each call (`sharing.ListDrives`) and compares them with the cursor:

- A drive missing from the cursor starts from scratch.
- A drive in the cursor but no longer listed (revoked, left) produces no entry of its own. The member's stack already destroys the shortcut of the drive when the member leaves it (`RevokeRecipientBySelf`) or is removed from it (`RevokeByNotification`), through `cleanShortcutID` in `model/sharing/sharing.go`. That deletion comes through `self`. The shortcut is referenced by the sharing, whose ID is the `driveId`, so the client deletes the docs of that drive when it gets the deletion of its shortcut.
- `cleanShortcutID` can fail without telling its callers, and the shortcut then stays. So the feed keeps such a drive in the cursor, without reading it, until no shortcut references its sharing: on each call, it destroys the shortcuts still referenced (`destroyReferencedShortcutFiles`), and drops the drive from the cursor once none is left. A failed cleanup is retried at the next call, instead of leaving the client with a drive that never changes again.
- A drive whose owner URL differs from the one in the cursor has moved with its owner's instance: its position belongs to the old database, so it starts from scratch, with nothing in the response to tell it apart. Its docs come again as updates of the same keys. A doc deleted between the last read of the client and the export of the owner's instance stays on the client: the window is short and an instance move is rare, so this is a known limit.

### Paging and failures

- The sources are read in parallel, a bounded number at a time, each with a timeout. A source past its timeout is handled as a drive owner that does not answer.
- With `limit`, each source reads a share of it, at least 100 entries. When the merged page holds more than `limit` entries, the stack cuts sources at an entry and keeps the `seq` of that entry as their position: every change carries its own `seq`.
- `pending` is above 0 when a source was cut or has changes left. Clients only compare it with 0, and call again while it is above 0.
- When a drive owner does not answer, its position stays as it was in the cursor, `errors` lists the drive with the status, and the source adds nothing to `pending`, so the client does not loop on it. The other sources are returned.

### Phase 2: one read per owner

Phase 1 above reads the owner's database once per drive. Phase 2 reads it once per owner:

- The owner exposes `POST /sharings/drives/_changes`, whose body lists the drives with one token each (`{"drives": {"<sharing id>": "<token>"}}`). Each token is checked as the drive feed checks it today, so a token never opens more than its own drive. The route does one `PostChanges` under one VFS lock and matches each doc against every drive root of the body.
- A doc under nested drives comes once, with the most specific drive the member belongs to, as `preferredDrive` (`model/sharing/effective_access.go`) chooses. A doc that moves from drive A to drive B of the owner comes once with the `driveId` of B: same `_id`, so the client updates it under B.
- A doc outside every drive of the body comes as a deleted entry without `driveId`: the member reads no drive of that owner where it is.
- The cursor then holds one position per owner instead of one per drive.
- A drive added for an owner already in the cursor enters the owner's read at once: no deleted entry is made up for its docs, and its changes after the owner's position come with the others. Its history before that position comes from a second read of the drive alone, from scratch, which keeps its own position in the cursor and stops once its `pending` is 0. The two reads overlap, which only replays changes the client already has: replaying a revision changes nothing, and CouchDB feeds already deliver some changes twice.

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
  U->>U: add driveId, rewrite paths, drop well-known deleted IDs, build cursor
  U-->>C: {last_seq: <cursor>, pending, results, errors}
```

## Consequences

- A client keeps one cursor and makes one call per page, for its own files and every drive.
- Clients need these changes before they use the unified feed:
  - `fetchChanges` in cozy-stack-client returns `errors`; it returns only `newLastSeq`, `pending` and `results` today (`packages/cozy-stack-client/src/FileCollection.js` on the master of cozy-client, and the same in the 57.2.0 that Desktop installs).
  - Desktop keeps keying remote docs by `_id` (`byRemoteId` view in `core/pouch/index.js`), applies made-up deletions only under their `driveId`, holds the deletions as above, and deletes the docs of a drive when its shortcut is deleted.
  - The mobile apps read personal files with `fetchChanges` instead of the PouchDB protocol, as `cozy-pouch-link` already does for drives, with the same rules.
- Phase 1 changes nothing for the owner's instance: it still reads its database once per drive, and the unrelated deleted entries, creations aside, still come once per drive. Phase 2 brings both down to once per owner.
- Code: `changesFeed` in `web/files/files.go` splits computing the feed from writing the response, its filter accepts several roots, and `SharedDriveChange` makes up no deletion for a first revision. The cursor and the merge go in `model/sharing`. `docs/files.md` documents the parameter.
- Delivery in three pull requests: the `changesFeed` split and the multi-root filter, then phase 1, then phase 2.

## Alternatives considered

- Keep one feed per drive, merged by the clients: this is the current state described above.
- A drive-only feed, `GET /sharings/drives/_changes`: the client would still poll its own files on the side. Personal files are the base of the feed, and clients already call `/files/_changes`.
- A journal of drive changes pushed by the owner into the recipient's database: drives keep the files on the owner only (`docs/shared-drives.md`), and this would add a write path on every change.
- A CouchDB filter or view per drive: a file doc stores no path, so CouchDB cannot tell which drive a doc belongs to.
- Keying drive docs by (`driveId`, `_id`): a move between two drives of one owner would show up as a new doc, with no word on the old key.
- Keying drive docs by (owner URL, `_id`): the URL changes when the owner's instance moves while the IDs stay, so every doc of that owner would show up as a new one.
- Listing the removed drives in the response: the deletion of the shortcut already tells the client.
- Listing the drives that restart after an owner move, for the client to delete the docs it does not get again: every client would track the docs of a full read for a short window of a rare event.

## Open questions

- Nested drives: one entry with the most specific drive (proposed above), or one entry per drive?
- The name of the parameter, `include_drives`.
- A member who trashes the shortcut of a drive without leaving it: the drive stays in the feed, with no place in the member's tree for its paths.
- Whether `GET /data/io.cozy.files/_changes` should follow.
- Realtime: a client reads one feed but still needs one websocket per drive (`GET /sharings/drives/:id/realtime`) to know when to read it again. One subscription covering its own files and every drive would match the feed; the per-drive relay of `web/sharings/realtime.go` shows how the stack forwards the events of one drive.
