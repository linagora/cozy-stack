# One capture for the activity of Drive: implementation

Details of [ADR 019](019-adr-drive-activity-capture.md): the event, where it comes from, and its consumers. The code is in `model/capture` (the event, the consumers) and `web/middlewares/capture.go` (who makes a request).

## The event

An event is one action. It has no count: grouping belongs to the consumers.

| Field | Holds |
|---|---|
| Action | one of the actions listed below |
| Item | the file or folder: its id, its type (`file` or `directory`), its name, the id of its folder, its MIME type and its class |
| Actor | who acts, as the request resolves it (`middlewares.ResolveRequestActor`): name, email, domain, whether it is the owner of the instance, or somebody who is not named (the visitor of a link, or the holder of a preview code who has not accepted the sharing). A member who acts with their code, a drive code included, is named by that member alone: name, email and domain |
| Via | what the action went through: a sharing, shared drives included, or a public link, with its id. Empty when the owner of the instance acts with their own token |
| Time | when the stack saw the action |

- `directory` is the type the stack stores. People and other services say "folder": it is the same thing.
- The MIME type and the class tell a note, a shortcut or an Office document from another file. There is no field and no action for them.
- No IP: the public link events keep theirs in their own documents (see "Not consumers yet").
- `capture` cannot import `web/middlewares`, `model/sharing` or `model/office`: `model/office` calls it, and `model/sharing` imports `model/office`. So the actor has its own type (`capture.Actor`), which the callers fill, and `Via` holds an id, not a `*sharing.Sharing`.
- The request actor has no email. The event takes the name and the email of the member from the sharing, as its owner knows them: the public name, which the member chooses, is used only when the owner has no name for them. The event of the owner has no name and no email, as each write would read the settings of the instance: a consumer that needs them reads them from the instance it is given.

## Actions

| Action | Means | On | Comes from |
|---|---|---|---|
| `created` | a file or folder appears: an upload, a copy, a new note, a new folder, a move to another drive | file, directory | the write routes, and the moves between drives |
| `updated` | the content of a file is replaced | file | an upload over the file, a restored version, a note change, an Office save |
| `renamed` | a pointer file gets a new name in the same folder without changing type | pointer file | `PATCH /files` and the shared-drive metadata route, with `pointers.rename_events` |
| `trashed` | a file or folder is moved to the trash | file, directory | the trash routes, and `move_to_trash` in a `PATCH` |
| `restored` | a file or folder is taken out of the trash | file, directory | the restore routes |
| `moved` | a pointer file goes to another folder of the same instance | pointer file | `POST /sharings/drives/move`, between two folders of one instance |
| `opened`, planned | the content of a file is fetched to be shown, or a folder is listed | file, directory | the read routes |
| `downloaded`, planned | a file, a folder or an archive is downloaded | file, directory | the read routes |

- The words are those used by the other features: `opened` and `downloaded` in `model/publiclink`, `created` and `updated` in `model/driveactivity`.
- Ordinary renames, moves inside a drive, permanent deletions and other metadata changes give no event. A folder gives one event, not one per file it holds.
- `renamed` is told for a pointer renamed within its folder, by `PATCH /files` and by the routes of a shared drive, when the stack setting `pointers.rename_events` is on (off by default), and the event keeps the item as it was before. The pointer consumer maps it to `com.twake.drive.file.updated.v1` on `activity`, with `from.name`, for a file that holds the identity of a document, not for a copy waiting for its own. On the routes of a drive, the pointer must belong to the requested drive. A request forwarded with only the drive credential, or with a different original person than the member of that credential, gives `by: other` and no named author.
- This version has `created`, `updated`, `renamed`, `trashed`, `restored` and `moved`. `opened` and `downloaded` come with the pull request of the reads, which adds them to `model/capture`. They are told from the read routes. [ADR 016](016-adr-drive-notifications.md) (point 1) lists them, with their rules: `Dl=1`, the `Range` header, the temporary links, the document server. The read of the metadata of a file (`GET /files/:file-id`), a thumbnail and a `HEAD` are never an event.

## Where the events come from

Every event comes from `capture.Record`, called once the action has succeeded.

| Called from | For | Who acts |
|---|---|---|
| The handlers of `web/files`, `web/notes` and `web/shortcuts` that write a file or folder | the personal drive, the shared drives (their requests run these handlers through the proxy), the public links | `middlewares.RecordWrite(c, action, item)`: the actor, and the sharing or link of the request |
| The shared-drive metadata handler (`web/sharings/drives.go`) | a pointer rename inside its folder | the original actor, not the proxy credential |
| The moves and copies to a shared drive of the same stack (`web/sharings/move.go`) | the folders and files they create on the destination, or the one they move between two drives of an instance | the member, as the owner of the drive knows them, and the drive |
| The routes that read a file or list a folder, next to `RecordActivity` and the `Track*` calls of `web/publiclinkevents` (ADR 016, point 1), not yet | the reads: `opened`, `downloaded` | the actor, and the sharing or link of the request |
| The change of a note (`PatchNote`) | the notes: `updated` | the actor, and the sharing or link of the request |
| The save of an Office document (`saveFile` in `model/office`), called by the document server | the Office documents: `updated` | each person who opened the editing session with the right to write, the owner of the instance included, with the sharing or link they came through (ADR 016, point 2) |

- `Record` calls, in the request, each consumer whose `wants` accepts the event. A consumer that panics is logged and stops neither the others nor the request.
- A new content gives `updated` only when its size or its checksum changes.
- A move that deletes its source gives its event before the deletion, which can fail.
- A route that fails after its write gives no event, such as a new note whose trigger cannot be set up (`note.Create`). A client that retries creates a second item, which gives one.
- The jobs and the imports (unzip, trash, `model/move`, `model/nextcloud`), and the replication of the synchronized shares, give no event.
- A route that forgets the call gives no event, and nothing else tells.
- A konnector or a service that writes through the API gives an event as any request: its actor is the instance.
- The automatic writes of the flagship app of the owner (`isAutomaticWrite` in `web/files`), such as the photo backup, give no event.

### The write routes

The routes that a member or the visitor of a link can reach, and that write a file or folder. `/sharings/drives/:id` gives the same routes as `/files` for a shared drive.

| Route | Event |
|---|---|
| `POST /files/` and `POST /files/:file-id`, for a file (an imported note included) or a folder | `created` |
| `POST /sharings/drives/:id/` and `POST /sharings/drives/:id/:file-id` | `created` |
| `PUT /files/:file-id`, `PUT /sharings/drives/:id/:file-id` | `updated`, when the content changes |
| `POST /files/:file-id/copy`, `POST /sharings/drives/:id/:file-id/copy` | `created` |
| `POST /files/revert/:file-id/:version-id` | `updated`, when the content changes |
| `POST /notes`, `POST /sharings/drives/:id/notes` | `created` |
| `POST /shortcuts` | `created` |
| `POST /sharings/drives/move`, to a shared drive of another instance of the stack, or a copy in the same instance | `created`, for each folder and file |
| `POST /sharings/drives/move`, to a shared drive of another stack | `created`, for each folder and file, on the stack of the owner, by the routes of `/sharings/drives/:id` |
| `POST /sharings/drives/move`, a move to another drive of the same instance | `created`, for the file or folder moved |
| `POST /sharings/drives/move`, a move inside a drive | none: only the metadata changes |
| `POST /sharings/drives/move`, to the personal drive of the person | none: they write in their own drive |
| `PATCH /files/:file-id`, `PATCH /files/`, `PATCH /files/metadata` | `trashed` with `move_to_trash`; `renamed` for a pointer renamed within its folder, with `pointers.rename_events` (`middlewares.RecordRename`); else none: a move or another metadata |
| `PATCH /sharings/drives/:id/:file-id` | `renamed` for a pointer within the requested drive that changes name without moving or changing type, with `pointers.rename_events`. A member trashes with `DELETE` |
| `DELETE /files/:file-id`, and the same on a shared drive | `trashed` |
| `POST /files/trash/:file-id`, and the same on a shared drive | `restored` |
| `DELETE /files/trash/:file-id`, and the same on a shared drive | none: a deletion |
| `POST /files/:file-id/versions`, and the same on a shared drive | none: a new version with the same content |
| the routes of the references (`relationships`), `POST /sharings/drives/:id/:file-id/drives` | none: metadata |
| `PATCH /notes/:id` | `updated`: a request with no step is refused |
| `PUT /notes/:id/title`, `POST /notes/:id/sync`, `PUT /notes/:id/schema` | none: a rename, the write of changes already captured, the schema of the editor |
| `POST /office/callback` | `updated`, when the content changes: one per person who opened the session with the right to write. A conflict copy made by the save gives it for the copy |
| `POST /office/keys/:key` | none: the conflict copy that the stack makes of a document |
| `PUT /sharings/:sharing-id/io.cozy.files/:id` and its `/metadata`, `POST /sharings/:sharing-id/_bulk_docs` | none: the synchronized shares are not supported |

A folder created with a `Path` (`POST /files/`) gives no event: it needs a permission on all the files, which neither a member nor a visitor has.

## Consumers

A consumer is a function that receives the events it wants. It adds itself at startup:

```go
// A Consumer is called for each event it wants, one at a time, outside the
// request and the lock of the VFS. It logs its own errors.
type Consumer func(inst *instance.Instance, e Event)

func Register(wants func(Event) bool, consumer Consumer)
```

- `wants` is called in the request, so it reads only the event, with no I/O: the action, the item, the owner, the kind of `Via`. The instance of an event is loaded (one read of the global database) only when a consumer wants it.
- The consumer can then read the flags and its settings. It first checks what costs nothing, such as the context of the instance.
- A consumer that groups keeps its own window in Redis, bounds it, and flushes it with its own job, as `model/driveactivity` does today (`store.add`, `scheduleFlush`, `take`, `drop`).

| Consumer | Takes | Leaves out | Groups | Sends out | Turned on by | Today |
|---|---|---|---|---|---|---|
| Mails ([ADR 016](016-adr-drive-notifications.md)) | what the toggles of the owner select (below), through a shared drive or a public link | what the owner does, the synchronized shares, the instances that do not own the sharing, the toggles that are off | per sharing or link, by person, item and action | mails, from the journal `io.cozy.sharings.activity` | the flag `drive.sharing-activity.enabled` | proposed |
| Shared drive digest ([ADR 010](010-adr-drive-activity-digest.md)) | `created`, `updated`, `trashed` (to add) on a file, by a member of a shared drive that reports its activity | the events without a member's email | per drive, by member and folder | one event per member and top folder on the `activity` exchange | `activity: true` on the drive | on master, with its own capture (`driveactivity.Count`) |
| Drive events ([#5362](https://github.com/linagora/cozy-stack/pull/5362)) | `created`, `updated`, `trashed` (to add) on a file, in the personal drive | for its author to say | the updates of a file | one CloudEvent per file on the `activity` exchange | `drive_activity.file_events` in the context | open pull request, with its own capture |
| Pointer events ([ADR 012](012-adr-external-document-pointers.md)) | `trashed`, `restored` on a pointer file; `renamed`, and `moved` to another drive, on a pointer that holds the identity of a document | other files and other renames | none: one job per event | one CloudEvent per event on the `activity` exchange, read by the side services of Docs and Grist | a pointer file, which only the stack writes; for `renamed`, also `pointers.rename_events`; for `moved`, also `pointers.commands` | `model/pointer/events.go` |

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
| `activity` | the trash and restore of a pointer file | yes | `model/pointer/events.go` |

## Tests

- A file created and overwritten through `web/files` gives one event each, with the actor and the `Via` of the request.
- An upload gives one `created`.
- A move inside a drive gives no event. A rename gives no event except for an eligible Docs pointer on an instance that opts in.
- A trash and a restore give one event, for a file as for a folder that holds files.
- A token that stands for no person gives an event whose actor is a service, also through the shared drive proxy of the same stack.
- A folder moved to the drive of another instance gives one `created` per folder and file. Moved to another drive of the same instance, it gives one.
- The same content sent again, or restored, gives no event.
- Each route that gives an event in "The write routes" gives it with its actor.
- An Office save gives one event per person who opened the session with the right to write, the owner included, and none for a read-only member, a token that stands for no person, or somebody who left before the last person closed the document without a change.
- A consumer that panics stops neither the others nor the request.

## Pull requests

1. The `capture` package (the event, `Record`, `Register`), and its calls in the write routes.
2. `Record` for the reads, the note changes and the Office saves.
3. The notifications of ADR 016, in the order of its rollout (point 10).

The shared drive digest and the Drive events of #5362 can follow, each in a pull request of its own. The public link events and the recents keep their own hooks.
