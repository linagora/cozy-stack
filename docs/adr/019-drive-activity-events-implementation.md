# One capture for the activity of Drive: implementation

Details of [ADR 019](019-adr-drive-activity-events.md): the events, where they come from, the window, and the consumers. The names of types and functions are proposals, which the pull requests settle.

## The event

| Field | Holds |
|---|---|
| Kind | what happened, from the list below |
| Actor | who acts, as the request resolves it (`middlewares.ResolveRequestActor`): its kind (a member, or an anonymous holder of a link), name, email, domain, and whether it is the owner of the instance. Empty when nobody is named |
| Item | the file or folder: id, type, name, id of its folder |
| Access | what the action went through: the personal drive, a sharing, a shared drive or a public link, with its id |
| Count | the number of actions grouped in the window |
| Names | for grouped creations, the names of the first files, 5 at most |

- The time of an event is the start of its window.
- No IP: the public link events keep theirs in their own documents (see "Not consumers yet").
- The capture package cannot import `web/middlewares`, `model/sharing` or `model/office`: `model/office` calls it, and `model/sharing` imports `model/office`. So the actor has its own type there, the callers fill it, and the access is a kind and an id, not a `*sharing.Sharing`.

## Kinds

| Kind | When | Comes from |
|---|---|---|
| `file.created` | a file is created: an upload, a copy, a new note | the hook |
| `file.updated` | the content of a file is replaced | the hook for an upload over the file; `Record` for a note change and an Office save |
| `folder.created` | a folder is created | the hook |
| `item.moved` | a file or folder goes to another folder | the hook |
| `item.trashed` | a file or folder is moved to the trash | the hook |
| `item.opened` | a file is read to be shown, or a folder is listed | `Record` |
| `item.downloaded` | a file, a folder or an archive is downloaded | `Record` |

- The words are those of the stack's other events (`opened` and `downloaded` in `model/publiclink`, `created` and `updated` in `model/driveactivity`), and of the preference keys of [ADR 016](016-adr-drive-notifications.md).
- Renames, restores, permanent deletions and metadata changes give no event: no consumer needs them. A kind is added with the consumer that needs it.
- For `item.opened` and `item.downloaded`, ADR 016 (point 1) says when a read counts: the `Range` header, `Dl=1`, the temporary links, the document server.

## Where the events come from

### The hook, for writes

- The indexer of the VFS (`model/vfs/couchdb_indexer.go`) calls it after it writes one document: `CreateFileDoc`, `CreateNamedFileDoc`, `UpdateFileDoc`, `CreateDirDoc`, `CreateNamedDirDoc` and `UpdateDirDoc`. It gets the old and the new document, and finds the kind from what differs between them.
- The bulk writes do not call it. They follow an action on a folder, which gave its own event: the paths of the sub-folders when a folder moves (`MoveDir`), the `trashed` flag of the files of a folder moved to the trash (`setTrashedForFilesInsideDir`), and the content of a folder deleted for good (`DeleteDirDocAndContent`).
- The hook is a variable of `model/vfs` that the capture package sets, as `model/vfs` cannot import it. [#5464](https://github.com/linagora/cozy-stack/pull/5464) has such a hook (`vfs.FileChanged`, `vfs.DirChanged`): there must be one, not two.

### The mark

The hook does not know who acts. The caller says it on the document it writes, in memory: the mark is never stored. #5464 has such a mark (`vfs.Gesture`), with who acts and no access.

| Who marks | For | With |
|---|---|---|
| The handlers of `web/files`, `web/sharings` and `web/notes` that write a file or folder | the personal drive, the shared drives (their requests run these handlers through the proxy), the public links | `middlewares.GetActor(c)`, and the sharing or link of the request |
| The replicator (`web/sharings/replicator.go`) | the changes a member pushes in a synchronized share | the member of the request (`requestMember`), and the sharing |
| The `notes-save` job and the Office callback | the save of a note or an Office document | "already recorded": the hook skips it, as `Record` gave the event with its actors |
| Nobody | the jobs and the imports: unzip, trash, `model/move`, `model/nextcloud` | the event has no actor |

- A write that a new route forgets to mark still gives an event, without an actor. A consumer that names people drops it, and a consumer that counts changes keeps it.
- A konnector or a service that writes through the API is marked as any request: its actor is the instance, with `Person` false.

### `Record`, for what the hook cannot see

| Called from | Kind |
|---|---|
| The routes that read a file or list a folder, where the recents and the public link events already have a hook (ADR 016, point 1) | `item.opened`, `item.downloaded` |
| The change of a note (`PatchNote`) | `file.updated` |
| The Office callback, once per person of the editing session (ADR 016, point 2) | `file.updated` |

## The window

It is the window of `model/driveactivity` (`store.add`, `scheduleFlush`, `take`, `drop`), made common and bounded.

- One window per instance and access: one for the personal drive, one per sharing, one per public link. Its length is `drive_activity.window`, 30 seconds by default.
- An entry is an actor, an item and a kind, with a count. For `file.created`, the item is the folder, and the entry keeps the first names, as `samples` does today.
- A window has 500 entries at most (to settle). Past them, an action is counted in one entry per actor and kind, without item. `store.add` has no limit today: it is a `HINCRBY` on a hash that can get any number of fields.
- The first event of a window schedules its flush with an `@in` trigger. The flush job reads the entries, gives them to each consumer, then drops them. When a consumer fails, the job is tried again with the same entries.
- Before the window, the capture asks the consumers whether one of them wants the event. The answer comes from the instance, its context and its flags, with no read in CouchDB. When none does, nothing is written in Redis.
- Without Redis there is no window and no event.

## Consumers

A sketch of what a consumer gives the capture:

```go
type Consumer interface {
	// Wants tells, without any I/O, if this consumer takes such events.
	Wants(inst *instance.Instance, access Access, kind Kind) bool
	// Flush handles the events of a closed window. It can be called again
	// for the same window, and must then do nothing twice.
	Flush(ctx context.Context, inst *instance.Instance, w Window, events []Event) error
}
```

| Consumer | Takes | Leaves out | Output | Stores | Turned on by | Today |
|---|---|---|---|---|---|---|
| Notifications ([ADR 016](016-adr-drive-notifications.md)) | `item.opened`, `item.downloaded`, `file.updated`, `file.created`, `folder.created`, through a sharing, a shared drive or a public link | what the owner does, the events without an actor, the switches that are off | mails, instant or in a digest | `io.cozy.sharings.activity`, 15 days | the flag `drive.sharing_activity.enabled` | proposed |
| Shared drive digest ([ADR 010](010-adr-drive-activity-digest.md)) | `file.created`, `file.updated`, `item.trashed` for a file, by a member of a shared drive | the events without a member's email | `com.twake.drive.folder.changed.v1` on `activity`, per member and top folder | nothing | `activity: true` on the drive | on master, with its own capture (`driveactivity.Count`) |
| Drive events ([#5362](https://github.com/linagora/cozy-stack/pull/5362)) | `file.created`, `file.updated`, `item.trashed` for a file, in the personal drive | for its author to say; today a change the owner did not make in person is published without `twakeactorid` | `com.twake.drive.file.{created,updated,deleted}.v1` on `activity`, to the owner by `uuid` | nothing | `drive_activity.file_events` in the context | open pull request, with its own capture |

With the capture, the Drive events can also take the folder events and the entries without item, which they have no event for today.

### Not consumers yet

| Feature | Its own capture | Why later |
|---|---|---|
| Public link events | `web/publiclinkevents` (`Record`, `TrackFile`, `TrackArchive`, `TrackPreparedFile`), one document per event in `io.cozy.public_links.events` | the per-link report keeps the IP of each event and counts a download when its link is prepared, so a window would change the report |
| Recents ([ADR 007](007-adr-server-side-recents.md)) | `RecordActivity`, `recordEdit`, in `io.cozy.files.recents` | they are written on the instance of the person who acts, not on the owner's |
| `sharing-file-changed` mail | `MaybeNotifyFileCreated`, `MaybeNotifyShareByLinkUpload` | ADR 016 (point 9) replaces it |

## What leaves the stack

| Exchange | Type or routing key | Published by | Fed by the capture |
|---|---|---|---|
| `activity` | `com.twake.drive.folder.changed.v1` | the shared drive digest | yes |
| `activity` | `com.twake.drive.file.{created,updated,deleted}.v1` | the Drive events (#5362) | yes |
| `activity` | `com.twake.drive.share.received.v1` | #5362, when a sharing is received | no: it is not an action on a file |
| `activity` | `com.twake.drive.org_drive.{ready,removed}.v1` | `model/orgdrive` | no: the answer to a command |
| `quota` | `storage.usage.reported` | `model/driveusage` | no: a measure |
| `integrations` ([ADR 077 of twake-adr](https://github.com/linagora/twake-adr/pull/11)) | the pointer events | #5464, on `activity` in its draft | no: integration events |

The envelope is `rabbitmq.CloudEvent` (`pkg/rabbitmq/cloudevent.go`). Each consumer builds its events and its ids: the capture publishes nothing.

## Tests

- A file created, overwritten, moved and trashed through `web/files` gives one event each, with the actor and the access of the request.
- A folder moved or trashed with files inside gives one event, for the folder.
- A write that nobody marked gives an event without an actor. The save of a note or of an Office document gives none, and `Record` gives one per person.
- A member who pushes a change in a synchronized share is its actor.
- Past the limit of the window, the counts are kept without item, and the hash stops growing.
- An event that no consumer wants writes nothing in Redis.
- A flush that runs twice gives each consumer the same events, and a consumer that failed is called again.
- The shared drive digest publishes the same events before and after it moves onto the capture.

## Pull requests

1. The hook and the mark in `model/vfs`. They come with #5464, or from a small pull request by its author before it. The mark needs the access next to who acts.
2. The capture package: the event, `Record`, the bounded window, the flush job, the registration of consumers. The shared drive digest becomes its first consumer, with its events unchanged.
3. The notifications of ADR 016, in the order of its rollout (point 10).
4. The Drive events of #5362 as a consumer, by its author.

The public link events and the recents can follow, each in its own pull request, once the questions above are settled.
