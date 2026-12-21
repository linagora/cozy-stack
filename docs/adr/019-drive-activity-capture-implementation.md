# One capture for the activity of Drive: implementation

Details of [ADR 019](019-adr-drive-activity-capture.md): the event, where it comes from, and its consumers. The code is in `model/capture` (the event, the consumers) and `web/middlewares/capture.go` (who makes a request).

## The event

An event is one action. It has no count: grouping belongs to the consumers.

| Field | Holds |
|---|---|
| Action | one of the words of "Actions" below |
| Item | the file or folder: its id, its type (`file` or `directory`), its name, the id of its folder, its MIME type and its class |
| Actor | who acts, as the request resolves it (`middlewares.ResolveRequestActor`): name, email, domain, whether it is the owner of the instance, or somebody who is not named (the visitor of a link, or the holder of a preview code who has not accepted the sharing). A member who acts with their code, a drive code included, is named by that member alone: name, email and domain. Somebody who writes in a shared drive through a link of a member uses the drive code of that member, so the event names the member |
| Via | what the action went through: a sharing, shared drives included, or a public link, with its id. Empty when the owner of the instance acts with their own token |
| Time | when the stack saw the action |

- `directory` is the type the stack stores. People and other services say "folder": it is the same thing.
- The MIME type and the class tell a note, a shortcut or an Office document from another file. There is no field and no action for them.
- No IP: the public link events keep theirs in their own documents (see "Not consumers yet").
- `capture` cannot import `web/middlewares`, `model/sharing` or `model/office`: `model/office` will call it, and `model/sharing` imports `model/office`. So the actor has its own type (`capture.Actor`), which the callers fill, and `Via` holds an id, not a `*sharing.Sharing`.
- The request actor has no email. The event takes the name and the email of the member from the sharing, as its owner knows them: the public name, which the member chooses, is used only when the owner has no name for them. The event of the owner has no name and no email, as each write would read the settings of the instance: a consumer that needs them reads them from the instance it is given.

## Actions

| Action | Means | On | Comes from |
|---|---|---|---|
| `created` | a file or folder appears: an upload, a copy, a new note, a new folder, a move to another drive | file, directory | the write routes, and the moves between drives |
| `updated` | the content of a file is replaced | file | an upload over the file, a restored version, a note change, an Office save |
| `trashed` | a file or folder is moved to the trash | file, directory | the trash routes, and `move_to_trash` in a `PATCH` |
| `restored` | a file or folder is taken out of the trash | file, directory | the restore routes |
| `opened` | the content of a file or its big thumbnail is read to be shown, a folder of a shared drive is listed, or the public page of a link is served | file, directory | the read routes |
| `downloaded` | a file, a folder or an archive is downloaded | file, directory | the read routes |

- The words are those used by the other features: `opened` and `downloaded` in `model/publiclink`, `created` and `updated` in `model/driveactivity`.
- Renames, moves inside a drive, permanent deletions and metadata changes give no event: the notifications do not need them. An action is added with the consumer that needs it: the pointer events added `trashed` and `restored`. A folder gives one event, not one per file it holds.
- `opened` and `downloaded` are told from the read routes (see "The read routes"), with the rules of [ADR 016](016-adr-drive-notifications.md) (point 1): `Dl=1`, the `Range` header, the temporary links. The read of the metadata of a file (`GET /files/:file-id`), a `tiny` or `small` thumbnail and a `HEAD` are never an event.

## Where the events come from

Every event comes from `capture.Record`, called once the action has succeeded.

| Called from | For | Who acts |
|---|---|---|
| The handlers of `web/files`, `web/notes` and `web/shortcuts` that write a file or folder | the personal drive, the shared drives (their requests run these handlers through the proxy), the public links | `middlewares.RecordWrite(c, action, item)`: the actor, and the sharing or link of the request |
| The moves and copies to a shared drive of the same stack (`web/sharings/move.go`) | the folders and files they create on the destination, or the one they move between two drives of an instance | the member, as the owner of the drive knows them, and the drive |
| The routes that read a file or list a folder of a drive, next to `RecordActivity` and the `Track*` calls of `web/publiclinkevents` (ADR 016, point 1) | the reads: `opened`, `downloaded` | `files.RecordRead(c, action, item)`: the actor, and the sharing or link of the request, or those of the request that asked for the temporary link or the thumbnail |
| The public page of a link (`web/apps/serve.go`) | `opened`, on what the link shares | the owner with their session, else nobody, and the link |
| The change of a note (`PatchNote`), not yet | the notes: `updated` | the actor, and the sharing or link of the request |
| The Office callback (ADR 016, point 2), not yet | the Office documents: `updated` | each person of the editing session |

- `Record` calls, in the request, each consumer whose `wants` accepts the event. A consumer or a `wants` that panics is logged and stops neither the others nor the request.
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
| `POST /files/` and `POST /files/:file-id`, for a file (an imported note included) or a folder | `created`, except for the `Path` of a folder that already exists |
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
| `PATCH /files/:file-id`, `PATCH /files/`, `PATCH /files/metadata` | `trashed` with `move_to_trash`, else none: a rename, a move or another metadata |
| `PATCH /sharings/drives/:id/:file-id` | none: a rename, a move or another metadata. It ignores `move_to_trash`: a member trashes with `DELETE` |
| `DELETE /files/:file-id`, and the same on a shared drive | `trashed` |
| `POST /files/trash/:file-id`, and the same on a shared drive | `restored` |
| `DELETE /files/trash/:file-id`, and the same on a shared drive | none: a deletion |
| `POST /files/:file-id/versions`, and the same on a shared drive | none: a new version with the same content |
| the routes of the references (`relationships`), `POST /sharings/drives/:id/:file-id/drives` | none: metadata |
| `PATCH /notes/:id`, `PUT /notes/:id/title`, `POST /notes/:id/sync`, `PUT /notes/:id/schema` | `updated`, not yet |
| `POST /office/callback` | `updated`, not yet |
| `POST /office/keys/:key` | none: the conflict copy that the stack makes of a document |
| `PUT /sharings/:sharing-id/io.cozy.files/:id` and its `/metadata`, `POST /sharings/:sharing-id/_bulk_docs` | none: the synchronized shares are not supported |

A folder created with a `Path` (`POST /files/`) needs a permission on all the files, which the visitor of a link can have. With `Recursive`, the folder at the end of the path gives the event, not the parents created with it.

### The read routes

The routes that read a file, or list a folder. `/sharings/drives/:id` gives the same routes as `/files` for a shared drive, unless the table says otherwise.

| Route | Event |
|---|---|
| `GET /files/download/:file-id`, `GET /files/download` | `opened`, or `downloaded` with `Dl=1` |
| `POST /files/downloads` | none: it only gives a temporary link |
| `GET /files/downloads/:secret/:name` | as a content, for the person who asked for the link |
| `POST /files/archive` | `downloaded`, for each file or folder asked for |
| `GET /files/archive/:secret/:name` | none: the archive was counted when it was asked for |
| `GET /sharings/drives/:id/:file-id`, for a folder | `opened`, on the root of the drive; none for the visitor of a link, whose public page gives it |
| `GET /files/:file-id` for a file or a folder, `GET /files/metadata`, the other lists, the searches and `size` | none: metadata |
| `GET /files/download/:file-id/:version-id`, and the temporary link of an old version | none |
| `GET /files/:file-id/thumbnails/:secret/:format` | `opened` for `medium` and `large`, for the person who asked for the listing or the file; none for `tiny` and `small`, nor for a thumbnail not made yet |
| `GET /notes/:id` | `opened` |
| `GET /notes/:id/open`, `GET /editor/:file-id/open` | none: the read that follows gives the event |
| `GET /notes/:id/text`, `GET /notes/texts`, `GET /notes/:id/steps`, the images of a note | none: only `GET /notes/:id` is the opening of a note |
| `GET /office/:file-id/open` | `opened`; the document server then reads the content through a temporary link that nobody asked for, which gives nothing |
| `GET /shortcuts/:file-id` | none: Drive reads each shortcut to show its icon in a list |
| The public page of a link | `opened`, on the file or folder that the link shares; none for a link that shares several of them |

- A content gives its event when it starts to be sent, as the public link events do: a download stopped halfway counts.
- A content read by ranges gives its event with the range that starts at `bytes=0-`.
- What a link shares gives no second `opened` when its content or its thumbnail is read: its public page has given it.
- The desktop client gives none of these events. `middlewares.Actor` tells it (`Desktop`). For an owner on another stack, the drive proxy sends it in `X-Cozy-Client-Kind`, and deletes the one that a client sends to it. A member who calls the stack of the owner with their drive code can send the header themselves, as a client can declare the `desktop` kind: these reads are a best effort, not an audit trail. A stack without this header counts the reads of its desktop clients.
- The person who asks for a temporary link, or for files with the links of their thumbnails, is kept in the download store (`SetFileReaders`), under a key that no secret gives access to, with the expiry of the secret. Nothing is kept for the owner nor for the desktop client, so their secrets give no event.
- A thumbnail that the browser shows from its cache without a request gives no event. One that it checks again gives one, even when the answer is `304 Not Modified`, as for a content.
- A copy or a move between a drive and another stack reads the drive with the token of the member: the owner sees the files copied out as `opened`, and the drive as `opened` when files come in. On the same stack, neither is.

## Consumers

A consumer is a function that receives the events it wants. It adds itself at startup with `capture.Register(wants, consumer)` ([`model/capture/capture.go`](../../model/capture/capture.go)).

- `wants` and the consumer are called in the request. Two requests can call them at the same time: what they share between calls needs a lock.
- `wants` reads only the event, with no I/O: the action, the item, the owner, the kind of `Via`.
- The consumer can then read the flags and its settings. It first checks what costs nothing, such as the context of the instance.
- A consumer that groups keeps its own window in Redis, bounds it, and flushes it with its own job, as `model/driveactivity` does today (`store.add`, `scheduleFlush`, `take`, `drop`).

| Consumer | Takes | Leaves out | Groups | Sends out | Turned on by | Today |
|---|---|---|---|---|---|---|
| Mails ([ADR 016](016-adr-drive-notifications.md)) | what the toggles of the owner select (below), through a shared drive or a public link | what the owner does, the synchronized shares, the instances that do not own the sharing, the toggles that are off | per sharing or link, by person, item and action | mails, from the journal `io.cozy.sharings.activity` | the flag `drive.sharing-activity.enabled` | proposed |
| Shared drive digest ([ADR 010](010-adr-drive-activity-digest.md)) | `created`, `updated`, `trashed` (to add) on a file, by a member of a shared drive that reports its activity | the events without a member's email | per drive, by member and folder | one event per member and top folder on the `activity` exchange | `activity: true` on the drive | on master, with its own capture (`driveactivity.Count`) |
| Drive events ([#5362](https://github.com/linagora/cozy-stack/pull/5362)) | `created`, `updated`, `trashed` (to add) on a file, in the personal drive | for its author to say | the updates of a file | one CloudEvent per file on the `activity` exchange | `drive_activity.file_events` in the context | open pull request, with its own capture |
| Pointer events ([ADR 012](012-adr-external-document-pointers.md)) | `trashed`, `restored` on a pointer file | the other files | none: one job per event | one CloudEvent per event on the `activity` exchange, read by the side services of Docs and Grist | a pointer file, which only the stack writes | `model/pointer/events.go` |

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
- A rename and a move inside a drive give no event, for a file as for a folder that holds files.
- A trash and a restore give one event, for a file as for a folder that holds files.
- A token that stands for no person gives an event whose actor is a service, also through the shared drive proxy of the same stack.
- A folder moved to the drive of another instance gives one `created` per folder and file. Moved to another drive of the same instance, it gives one.
- The same content sent again, or restored, gives no event.
- Each route that gives an event in "The write routes" gives it with its actor.
- Each route that gives an event in "The read routes" gives it with its actor, on the two proxies of the shared drives, through a link and for the owner.
- A temporary link names the person who asked for it, whoever uses it.
- A `medium` or `large` thumbnail names the person who asked for the listing or the file, for each listing that a member or a visitor can ask for. A `tiny` or `small` one gives no event.
- The desktop client gives no read on the two proxies, and a client that sends the header to the proxy of its stack does not hide its reads.
- A consumer or a `wants` that panics stops neither the others nor the request.
- A folder created by its path gives one event, and none when it already exists.
- A link of a member gives the same actor on the two proxies of the shared drives.

## Pull requests

1. The `capture` package (the event, `Record`, `Register`), and its calls in the write routes.
2. `Record` for the reads, the note changes and the Office saves.
3. The notifications of ADR 016, in the order of its rollout (point 10).

The shared drive digest and the Drive events of #5362 can follow, each in a pull request of its own. The public link events and the recents keep their own hooks.
