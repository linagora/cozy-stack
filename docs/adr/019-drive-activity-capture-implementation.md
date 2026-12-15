# One capture for the activity of Drive: implementation

Details of [ADR 019](019-adr-drive-activity-capture.md): the event, where it comes from, and its consumers. The names of types and functions are proposals, which the pull requests settle. The package is called `capture` below.

## The event

An event is one action. It has no count: grouping belongs to the consumers.

| Field | Holds |
|---|---|
| Action | one of the six words below |
| Item | the file or folder: its id, its type (`file` or `directory`), its name, the id of its folder, its MIME type and its class |
| Actor | who acts, as the request resolves it (`middlewares.ResolveRequestActor`): name, email, domain, whether it is a person (`Person`), whether it is the owner of the instance, or an anonymous holder of a link. Empty when nobody is named |
| Via | what the action went through: the personal drive, a sharing, a shared drive or a public link, with its id. For a sharing: whether this instance owns it, and whether the drive reports its activity |
| Time | when the stack saw the action |

- `directory` is the type the stack stores. People and other services say "folder": it is the same thing.
- The MIME type and the class tell a note, a shortcut or an Office document from another file. There is no field and no action for them.
- No IP: the public link events keep theirs in their own documents (see "Not consumers yet").
- `capture` cannot import `web/middlewares`, `model/sharing` or `model/office`: `model/office` calls it, and `model/sharing` imports `model/office`. So the actor has its own type there, which the callers fill, and `Via` holds an id, not a `*sharing.Sharing`.
- The request actor has no email today. The capture pull request adds it, as the digest names its members by email.

## Actions

| Action | Means | On | Comes from |
|---|---|---|---|
| `created` | a file or folder appears: an upload, a copy, a new note, a new folder | file, directory | the hook |
| `updated` | the content of a file is replaced | file | the hook for an upload over the file; `Record` for a note change and an Office save |
| `moved` | a file or folder goes to another folder | file, directory | the hook; `Record` for a move between two drives |
| `trashed` | a file or folder is moved to the trash | file, directory | the hook |
| `opened` | the content of a file is fetched to be shown, or a folder is listed | file, directory | `Record` |
| `downloaded` | a file, a folder or an archive is downloaded | file, directory | `Record` |

- The words are those of the code on master: `opened` and `downloaded` in `model/publiclink`, `created` and `updated` in `model/driveactivity`.
- Renames, restores, permanent deletions and metadata changes give no event: no consumer needs them. An action is added with the consumer that needs it.
- `opened` and `downloaded` are told from the read routes. [ADR 016](016-adr-drive-notifications.md) (point 1) lists them, with their rules: `Dl=1`, the `Range` header, the temporary links, the document server. The read of the metadata of a file (`GET /files/:file-id`), a thumbnail and a `HEAD` are never an event.

## Where the events come from

### The hook, for writes

- `capture` adds a listener with `couchdb.AddHook` on `io.cozy.files`, for the creations and the updates. `couchdb.RTEvent` calls it with the document the caller wrote, so a mark in memory is visible, and with the old document.
- Every write of a file or folder document ends there: the indexer of the VFS (`model/vfs/couchdb_indexer.go`), the indexer of the replication (`model/sharing/indexer.go`, which writes with `bulkForceUpdateDoc`), and the bulk writes.
- The listener tells the action from the two documents. The capture pull request writes these rules, with a test for each case that looks like another:
  - an upload creates the file in two steps, a first revision with `trashed: true`, then the real one;
  - a replicated creation is an update with no old document;
  - the files of a folder moved to the trash or restored only change their `trashed` flag (`setTrashedForFilesInsideDir`), and give nothing;
  - the sub-folders of a moved folder only change their `path` (`MoveDir`), and give nothing.
- A document that is neither a `*vfs.FileDoc` nor a `*vfs.DirDoc` is ignored.
- The listener is called while the VFS holds its lock (`afs.mu` and its S3 and Swift equivalents), which the stack processes share. It reads nothing and writes nothing: it builds the event from the two documents and the mark, and puts it in a queue in memory. One goroutine per stack process gives the events to the consumers. The queue has a limit: when it is full, the event is dropped and counted.
- [#5464](https://github.com/linagora/cozy-stack/pull/5464) adds its own hook in `model/vfs` (`vfs.FileChanged`, `vfs.DirChanged`) for the pointer events. The capture does not need it.

### The mark

A write does not say who acts. The caller says it on the document it writes, in memory. #5464 has such a mark (`vfs.Gesture`), with who acts.

- The mark holds the actor and `Via`, or "already recorded" when `Record` gave the event.
- It is never stored, and it cannot come from a request: the replication decodes the file a member sends into a struct that embeds `*vfs.FileDoc` (`FileDocWithRevisions`), so the mark is not a JSON field, and the replicator sets it after the decoding.

| Who marks | For | With |
|---|---|---|
| The handlers of `web/files`, `web/sharings` and `web/notes` that write a file or folder | the personal drive, the shared drives (their requests run these handlers through the proxy), the public links | `middlewares.GetActor(c)`, and the sharing or link of the request |
| The replicator (`web/sharings/replicator.go`) | the changes a member pushes in a synchronized share | the member of the request (`requestMember`), and the sharing |
| `writeFile` of `model/note` | every save of a note: its job, `POST /notes/:id/sync`, `PUT /notes/:id/schema` | "already recorded" |
| The Office callback | the save of an Office document | "already recorded" |
| The moves between two drives (`web/sharings/move.go`) | the folders and files they create on the destination | "already recorded" |
| Nobody | the jobs and the imports: unzip, trash, `model/move`, `model/nextcloud` | the event has no actor and no `Via` |

- The capture pull request lists the write routes a member or a link visitor can reach, says for each one whether it marks, and has a test for each. A route that forgets the mark gives an event that the notifications drop, and nothing else would tell.
- A konnector or a service that writes through the API is marked as any request: its actor is the instance, with `Person` false.

### `capture.Record`, for what a write cannot say

| Called from | Action |
|---|---|
| The routes that read a file or list a folder, next to `RecordActivity` and the `Track*` calls of `web/publiclinkevents` (ADR 016, point 1) | `opened`, `downloaded` |
| The change of a note (`PatchNote`) | `updated` |
| The Office callback, once per person of the editing session (ADR 016, point 2) | `updated` |
| A move of a folder or a file between two drives, once for what is moved | `moved` |

`Record` queues the event as the hook does.

## Consumers

A consumer is a function that takes the events it wants and ignores the others. It adds itself at startup:

```go
// A Consumer is called for every event, outside the lock of the VFS. It
// returns at once for an event it does not want, and logs its own errors.
type Consumer func(inst *instance.Instance, e Event)

func Register(c Consumer)
```

- A consumer can read the flags and its settings. It first checks what costs nothing: the action, the item, `Via`, the context of the instance.
- A consumer that groups keeps its own window in Redis, bounds it, and flushes it with its own job, as `model/driveactivity` does today (`store.add`, `scheduleFlush`, `take`, `drop`).

| Consumer | Takes | Leaves out | Groups | Sends out | Turned on by | Today |
|---|---|---|---|---|---|---|
| Mails ([ADR 016](016-adr-drive-notifications.md)) | what the toggles of the owner select (below), through a sharing, a shared drive or a public link | what the owner does, the events without an actor, the instances that do not own the sharing, the toggles that are off | per sharing or link, by person, item and action | mails, from the journal `io.cozy.sharings.activity` | the flag `drive.sharing_activity.enabled` | proposed |
| Shared drive digest ([ADR 010](010-adr-drive-activity-digest.md)) | `created`, `updated`, `trashed` on a file, by a member of a shared drive that reports its activity | the events without a member's email | per drive, by member and folder | one event per member and top folder on the `activity` exchange | `activity: true` on the drive | on master, with its own capture (`driveactivity.Count`) |
| Drive events ([#5362](https://github.com/linagora/cozy-stack/pull/5362)) | `created`, `updated`, `trashed` on a file, in the personal drive | for its author to say | the updates of a file | one CloudEvent per file on the `activity` exchange | `drive_activity.file_events` in the context | open pull request, with its own capture |

The names of what a consumer sends out, such as its CloudEvent types, are defined with that consumer, not here.

### A mail toggle is a filter

| Toggle in Drive | Action | On |
|---|---|---|
| File or folder accessed | `opened` | file, directory |
| File or folder downloaded | `downloaded` | file, directory |
| My files modified | `updated` | file |
| Files uploaded to my folders | `created` | file |
| Subfolders created | `created` | directory |

"Accessed", "modified" and "uploaded" are the words of the dialog and of the mails. The keys of the preferences are those of ADR 016 (point 6): they name toggles, not events.

### Not consumers yet

| Feature | Its own capture | Why later |
|---|---|---|
| Public link events | `web/publiclinkevents` (`Record`, `TrackFile`, `TrackArchive`, `TrackPreparedFile`), one document per event in `io.cozy.public_links.events` | the per-link report keeps the IP of each event and counts a download when its link is prepared |
| Recents ([ADR 007](007-adr-server-side-recents.md)) | `RecordActivity`, `recordEdit`, in `io.cozy.files.recents` | they are written on the instance of the person who acts, not on the owner's |
| `sharing-file-changed` mail | `MaybeNotifyFileCreated`, `MaybeNotifyShareByLinkUpload` | ADR 016 (point 9) replaces it |

## What the stack publishes today

For reference: what leaves the stack about a drive, and whether the capture feeds it. These names are defined where the last column says.

| Exchange | Message | Fed by the capture | Defined in |
|---|---|---|---|
| `activity` | the digest of a shared drive | yes | ADR 010 |
| `activity` | the file events of a personal drive | yes | #5362 |
| `activity` | a sharing received | no: it is not an action on a file | #5362 |
| `activity` | an organization drive ready or removed | no: the answer to a command | [ADR 009](009-adr-org-drive-provisioning.md) |
| `quota` | the usage of a drive | no: a measure | `model/driveusage` |
| `integrations` | the pointer events | no: integration events | #5464, [ADR 077 of twake-adr](https://github.com/linagora/twake-adr/pull/11) |

## Tests

- A file created, overwritten, moved and trashed through `web/files` gives one event each, with the actor and the `Via` of the request.
- An upload gives one `created`, not one per step of its creation.
- A folder moved or trashed with files and sub-folders inside gives one event, for the folder. A folder restored gives none.
- A folder moved between two drives gives one `moved`, and no `created` on the destination.
- A member who pushes a change in a synchronized share is its actor. A mark sent in the body of the request is ignored.
- A write that nobody marked gives an event without an actor. A save of a note, by its job or by a request, and a save of an Office document give none, and `Record` gives one per person.
- Each write route a member or a link visitor can reach gives an event with an actor.
- The listener makes no request to CouchDB or Redis.
- A full queue drops the event and counts it.

## Pull requests

1. The mark in `model/vfs`. It comes with #5464, or from a small pull request by its author before it.
2. The `capture` package: the event, `Record`, the listener, the queue, `Register`, the email of the request actor, and the list of the write routes with their marks.
3. The notifications of ADR 016, in the order of its rollout (point 10).
4. The shared drive digest and the Drive events of #5362 as consumers, once question 3 of the ADR is settled.

The public link events and the recents can follow, each in its own pull request.
