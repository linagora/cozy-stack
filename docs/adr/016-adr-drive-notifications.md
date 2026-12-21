# ADR: Notify owners of the activity on what they share

## Status

Proposed

## Date

2026-12-14

## Context

A Drive user wants an email when someone acts on what they share ([linagora/twake-drive#4706](https://github.com/linagora/twake-drive/issues/4706)). Five actions, one switch each:

| Switch | Default |
|---|---|
| File or folder accessed | on |
| File or folder downloaded | on |
| My files modified | off |
| Files uploaded to my folders | off |
| Subfolders created | off |

The email comes as it happens, as a daily digest or as a weekly digest. Drive shows the settings in a "Notification preferences" dialog, saves each switch when it changes, and keeps the per-link activity report of the share modal alongside.

The stack already captures some Drive activity in three places, for three consumers. We want one internal component for the activity of Drive, which this feature, the shared drive digest and the Drive events can share: [ADR 019](019-adr-drive-activity-capture.md) decides it, and this feature is one of its consumers. Its settings can stay in the stack in this version, but they must be able to move to the common notifications service of [ADR 077](https://github.com/linagora/twake-adr/pull/11) later.

### What exists

- **Notification center.** `model/notification/center` sends the stack's own notifications by mail through a category and a template. One category concerns sharings: `sharing-file-changed` (`model/sharing/notification.go`), one mail per file or folder created in a synchronized share, on the owner's instance, or through a public link. The members of a shared drive send none. It is off unless the context sets `sharing_notifications.enabled`. It does not check who created the file, so the owner's own uploads send it too. Updates send nothing.
- **Public link events.** With the flag `drive.public_link_events.enabled`, the owner's instance stores `io.cozy.public_links.events`: link created, updated, opened (the public page was served) and downloaded. An event names the link, not the item. A download is recorded only for the shared root (the single file, or the whole folder as an archive). The visitor is an IP, plus the domain of a Cozy instance when one is identified. These events are never purged. They feed the per-link CSV (`GET /permissions/:id/statistics`) and the report mailed when a link expires.
- **Shared drive digest** ([ADR 010](010-adr-drive-activity-digest.md), `model/driveactivity`). In the shared drive routes, the files a member creates, updates and trashes are counted per member and folder in Redis, published on RabbitMQ per top folder at the end of a window (30 s by default), then deleted. Only drives with `activity: true` are counted. Moves are not counted, and nothing is mailed.
- **Drive events** ([linagora/cozy-stack#5362](https://github.com/linagora/cozy-stack/pull/5362), open). CloudEvents `com.twake.drive.file.{created,updated,deleted}.v1` for a personal drive, published from the request handlers, not from the VFS. It groups the updates of a file in a window before publishing them (`groupUpdate`), and moves the reading of `drive_activity.window`, already on master in `driveactivity`, to a `window` package.
- **Recents** ([ADR 007](007-adr-server-side-recents.md)). Opening a note, an Office document or a file in the editor, and editing a file, record an activity in the recents of the person's own instance, not the owner's.
- **Request actor.** `middlewares.ResolveRequestActor` (`web/middlewares/actor.go`) resolves who acts on each permission check: the instance for the owner's tokens, the member for a share-interact code or an accepted share-preview code, an anonymous actor for a public link. The drive proxy keeps it when it swaps the token. The recents, the public link events and the trash (`TrashedBy`) read it.
- **Shared drive proxy.** Every request of a member, even from another stack, runs on the owner's instance (`proxy` in `web/sharings/drives.go`), which resolves the member behind the drive token (`sharedDriveInteractMember`: name, email). The owner's own requests carry no member.
- **Synchronized shares.** Each recipient reads and changes its own replicated copy, and the changes reach the owner by replication. Notes, Office documents and the files opened in an editor of Drive (Excalidraw, PDF) are the exception: every member edits them on the instance that created them (`ShouldOpenLocally` in `model/sharing/open_file.go`), which can be the owner's.
- **Periodic jobs.** The job system has `@daily` and `@weekly` triggers, and `@at` / `@in` triggers for a single run. Nothing builds a mail digest today.

### What is missing

1. No per-user notification preference: no switch, no frequency, no default.
2. Accesses and downloads are recorded only for public links, without the item inside the link, and only for the whole root on download. Nothing records them in shared drives.
3. The actor of a request is resolved, without an email. The actor of an Office save and of a temporary link is not.
4. "Modified" is not covered at all, "uploaded" and "subfolder created" only by the per-file `sharing-file-changed` mail, in synchronized shares and through public links.
5. No digest, no grouping per person and item ("Opened the folder 2 times", "Added 3 files"), and a bulk action counts as one event per file.
6. A weekly digest needs at least 7 days of events: the shared drive counts are deleted at the end of each window, and public link events are never purged.
7. No template for the instant mail or the digest.

## Decision

The issue and its Figma mockups, newer than the images of the issue, are the reference. The first version covers a bit less: the six product questions of this ADR are [answered on the issue](https://github.com/linagora/twake-drive/issues/4706#issuecomment-7766205138) with the simplest choice for each, and the points below apply them. Two cases are [not supported](https://github.com/linagora/twake-drive/issues/4706#issuecomment-7768610468): the synchronized shares (point 1), which replaces the first of these answers, and the move of an instance to another stack (point 4).

### 1. Where each action is captured

| Action | Public link | Shared drive |
|---|---|---|
| Accessed | public page served (exists); also a file opened inside a shared folder, the use of a temporary link without `Dl=1` included | `GET /sharings/drives/:id/:file-id` on a folder (see below), the `download` route and the use of a temporary link without `Dl=1`, and the note, Office and editor `open` routes |
| Downloaded | any file or archive, not only the root, at the same points as a shared drive | the `download` route and the use of a temporary link with `Dl=1`, and the request of an archive (`POST /archive`) |
| Modified | an upload over an existing file, a note change (`PatchNote`), an Office save (the callback of the document server) | where `driveactivity.Count` counts an update, an upload over an existing file with a share code of the drive (a file edited in an editor of Drive), a note change (`PatchNote`), an Office save (the callback of the document server) |
| Uploaded | the creation of a file, a `.cozy-note` one included (`createFileHandler` in `web/files/files.go`: `MaybeNotifyShareByLinkUpload` is not called for a note), its copy (`CopyFile` in `web/files/files.go`), and the creation of a note (`CreateNote`) | where `driveactivity.Count` counts a creation, and the creation of a note and the copy of a file (`CreateNote` and `CopyFile` in `web/sharings/drives.go`), which it does not count; also a copy or a move into the drive from elsewhere |
| Subfolder created | the folder creation route | the folder creation route |

A folder listed in a shared drive counts as an access to the root of the drive, whatever the folder: Drive calls the same route for each folder of the breadcrumb, so the folder of the request is not always the one the person opened.

A copy or a move into a shared drive counts as a creation, as the stack already sees it when the two drives are on different servers.

A temporary link (`POST /downloads`, then `GET /downloads/:secret/:name`) is counted when it is used, not when it is prepared: the viewer of Drive asks for the same link to show a PDF, a video, a sound or a text, and only a download adds `Dl=1` to it. The secret remembers the actor who asked for it, and this actor decides points 2 and 3: the drive proxy sets an anonymous one on this route, and a secret used on the owner's domain has none.

A read counts when it has no `Range` header or starts at `bytes=0-`, and does not come from the document server (`DocumentServer=1`), as in `saveOpenOfficeSession` (`web/files/files.go`). `Dl=1` is a hint of the client: the same bytes can be read without it, so "downloaded" means that the person asked Drive for a download. The reads of an OAuth client of the `desktop` kind are never counted: once the desktop client synchronizes the shared drives, it downloads every file of a drive, which nobody asked for. The client declares its kind itself, and `Dl=1` and `Range` are its choice too: "accessed" and "downloaded" are a best effort, not an audit trail.

The capture is the one of [ADR 019](019-adr-drive-activity-capture.md). The table says what it must see for this feature:

- The writes (uploaded, subfolder created, modified by an upload) come from `Record`, which each write route calls right after its write, with who acts and through which sharing or link. A route that forgets the call gives no event, and nothing else tells: so the capture PR lists the write routes a member or a link visitor can reach, says for each one whether it records, and tests it.
- The reads (accessed, downloaded), the note changes (`PatchNote`) and the Office saves come from `Record` too. For the reads, it is called next to `RecordActivity` and the `Track*` calls of `web/publiclinkevents`, where the recents and the public link events already have a hook, rather than from a new one. The save of a note (`writeFile` in `model/note`, by its job or by a request) and the one of an Office document (the callback of the document server) do not say who edited, so `Record` is called where the people are known, not from the save.

The table names the points known today. The capture PR starts from the list of the routes that read a file (`web/files`, `web/notes`, `web/office`, `web/editor`, `web/shortcuts`, `web/sharings/drives.go`) and says for each one whether it is captured, versions and shortcuts included.

A synchronized share sends none of the new notifications: they cover public links and shared drives only. Its `sharing-file-changed` mail stays (point 9). A member of such a share who edits a note, an Office document or a file opened in an editor does it on the instance that created it, which can be the owner's. The capture can see this edit, so the notifications leave out every sharing that is not a shared drive.

### 2. Who acted

- In a request handler (shared drive, public link, note change, upload with a share code): `middlewares.GetActor(c)`, with an `Email` field added to `Actor`.
- Office save: the document server does not say who saved. The save is attributed to the people who opened the editing session, as the recents do (`sessionParticipants` in `model/office/recents.go`), so someone who only read the document can be named. That list holds only the people whose instance is on this stack with the recents enabled: the notifications need the session to remember the member, or the link, as well.
- Public link: the actor is anonymous, with a neutral label, "Someone with the link", or the domain of the Cozy instance when one is identified. The IP stays in the public link events for the CSV and never goes into a mail.
- The mails name the person when they are known, for the reads too. They show a name, an email and an avatar, embedded in the mail: a remote image would tell the member when the owner reads it. The stack fetches the `/public/avatar` of the member's instance with `safehttp`, as `GetAvatar` does, with a size and a time limit. Anyone else, or a failed fetch, gets initials.

### 3. Who is notified

The owner of what is shared, through a public link or in a shared drive, for a public link made by a member of the drive too: the link lives on the owner's instance. The activity in an organization drive (`Sharing.OrgDrive`) notifies nobody, as its owner is an organization instance, not a person.

The owner's own actions notify nothing:

- In a request handler, the action is the owner's when the instance of the actor is the owner's one. It covers the owner's apps and konnectors. On a public link, where the actor is anonymous, the owner is recognized by the session of their instance, as `Record` of `web/publiclinkevents` does. A request without an actor is nobody's: a write gives no event, and a read is logged and not notified.
- Office save: it names the people of the session other than the owner, and notifies nothing when there is none.

`sharing-file-changed` (point 9) does not follow this rule: where it is still sent, it keeps telling the owner about their own uploads.

### 4. A journal on the owner's instance, fed by the shared capture

```mermaid
sequenceDiagram
  participant A as actor
  participant S as owner's instance
  participant K as Redis window
  participant J as flush job
  participant D as io.cozy.sharings.activity
  participant M as mail job
  A->>S: open, download, upload, update, create a folder
  Note over S: an action of the owner goes to the other consumers only
  S->>K: count (actor, sharing or link, item, action) in the window
  opt first event of the window
    S->>J: schedule a flush at the end of the window
  end
  J->>K: read the counts of the window
  J->>D: one document per (sharing or link, window), with a row per (actor, item, action) whose switch is on
  opt documents are not mailed yet and no mail job is pending
    J->>M: schedule it: in 5 minutes (instant) or at the end of the period (digest)
  end
  M->>D: read the documents not mailed yet
  M->>M: mail the owner
```

- The notifications are one consumer of the capture of [ADR 019](019-adr-drive-activity-capture.md), next to the shared drive digest (ADR 010) and the Drive events (#5362), which keep their own events and settings. An event names the actor, the action, the item and the sharing or link it went through. The rule of point 3 applies to the notifications only, after the capture: the Drive events also report what the owner does.
- The notifications keep their own window, as each consumer of the capture does (ADR 019, point 4), one per sharing or link. It lasts `drive_activity.journal_window` in the context, 5 minutes by default, and not `drive_activity.window`, the 30 s of ADR 010: a drive active all day gives fewer documents, and a person who reads for 10 minutes is not counted 20 times. Per action, the cost is a few single-key Redis commands, and the reading of the flag (Consequences). When the flush cannot be scheduled, the window is closed and the action is not counted: the next action opens a window and tries again. The first action of a window also schedules its flush in the request, as in ADR 010: one CouchDB write per window, for a read too. As in ADR 010 again, the notifications count nothing without Redis, and a Redis error drops the count.
- New doctype `io.cozy.sharings.activity`, on the owner's instance: the queue of what is to be mailed, not a log of every event. One document per sharing or link and per window holds the shared item (the file or folder at the root of the sharing or link: id, type, name), the window's start and the rows. A row holds the actor, the action, its target, the item, the count, the time of the last action, and the names of the first files for created files (5 at most, kept in the window with the count, as `samples` in `model/driveactivity/store.go`). Only the actions whose switch is on are written: the names and emails of the others are not kept, and turning a switch on does not mail what happened before.
- The format of a document:

```json
{
  "_id": "20261221T100000.000Z-sharing-<sharing id>",
  "via": { "type": "sharing", "id": "<sharing id>" },
  "window_start": "2026-12-21T10:00:00Z",
  "shared_item": { "id": "…", "type": "directory", "name": "Project", "dir_id": "…", "mime": "", "class": "" },
  "rows": [
    {
      "actor": { "name": "Bob", "email": "bob@example.net", "domain": "bob.example.net", "anonymous": false },
      "action": "created",
      "target": "file",
      "item": { "id": "…", "type": "directory", "name": "Photos", "dir_id": "…", "mime": "", "class": "" },
      "count": 3,
      "last_at": "2026-12-21T10:03:12.5Z",
      "names": ["a.jpg", "b.jpg", "c.jpg"]
    }
  ]
}
```

- `via.type` is `sharing` or `link`, and `action` is a word of the capture (`opened`, `downloaded`, `updated`, `created`). `target` is the type of what the action was done on, `file` or `directory`: it tells the created files, whose item is their folder, from a created folder. A row has no `item` beyond the limit below, nor when the folder of the created files no longer exists.
- A document without the mark of the mails (point 7) is not mailed yet.
- Nothing is written for a sharing or link that no longer exists at the end of the window, nor for a link without a single root, as the one of an album.
- A window has 500 entries at most. Beyond them, the counts are added to one entry per actor, action and target, without item or name: a few more per member of the sharing, and the visitors of a link are one anonymous actor. The limit is applied in the window, in Redis, so that a visitor who opens thousands of files decides neither the size of the window nor that of the document, which has one row per entry whose switch is on.
- The document's id derives from the sharing or link and the window, and a `409 Conflict` counts as written: a flush that runs again, as that of ADR 010 does (`MaxExecCount: 5`), writes nothing twice.
- The name is outside `io.cozy.files.*`, which Drive can fully read and write. The doctype is closed where `io.cozy.public_links.events` is: `model/permission/doctype.go` (data API), `web/realtime/realtime.go` (subscriptions), `model/job/scheduler.go` and `model/job/trigger_event.go` (event triggers), each with its test, as `WSPrivatePublicLinkEvents` for the realtime.
- The journal is neither exported nor imported with an instance, as `io.cozy.files.recents` (`model/move/export.go`, `model/move/importer.go`): after a move to another stack, the activity still to mail is lost. The importer writes the doctypes it does not know, so both have to skip it by name: a crafted archive could otherwise plant rows that are then mailed.
- Retention 15 days for every document, mailed or not: a weekly digest holds documents up to 7 days old, which leaves a week for a mail job that runs late or fails, and no name or email is kept forever when the mails never go out. A purge job per instance deletes the older documents: a document schedules it when none is pending, and it runs every day while documents remain. A trigger older than its delay is not pending: Redis has lost it, and it is replaced. It also schedules the mail job when documents are not mailed yet and none is pending.
- Public link events stay as they are for the per-link report. The two can differ: for a link to a single file, the report counts a download when the temporary link is prepared (`TrackPreparedFile` in `web/publiclinkevents/download.go`), so a file only shown in the viewer is a download in the report and an access in the mail. Their purge is out of this feature: they are still never deleted.

### 5. A bulk action is one event

- An action on a folder is one row for that folder: downloading a folder of 200,000 files is one event, not 200,000. A person who opens the files one by one makes one row per file, up to the limit of the window (point 4). Moves and deletions have no switch, so they give no notification.
- Files created in the same folder by the same person in the same window are one row, whose item is that folder, with a count and the names of the first files ("Added 3 files", then their names).
- The mails group the rows as the mockups do: per shared item, then per person and action, with the counts summed ("Opened folder 2 times") and the names of the first files or subfolders concerned, 5 at most, then "and 4,980 more".
- A mail has 50 lines at most, then the number of the others. In the first version, the details of these others are not shown anywhere: the mail has no CSV file and no "see more" button. The counters of a digest include them. The job reads the journal by pages, as `publiclink.ForEachEvent` does: what an outsider does through a link cannot make a mail too big to be sent.
- A file is accessed again only after the window: reading the pages of a PDF is one access. A file is modified again only after the window too, as a note changes many times while a person types. Downloads and creations add up. Beyond the limit of the window (point 4), where the files are not known, each action counts.

### 6. Preferences

- One settings document per instance, `io.cozy.settings.notifications`, read and written through `GET /settings/notifications` and `PUT /settings/notifications`. The data API refuses to write or delete it, as it does for `io.cozy.settings.instance`: only the route validates the document and reschedules the pending mail job. The route checks the permission on this document for `GET` and `PUT` (`middlewares.Allow`), not on the whole doctype: a `PUT` on it would also open the authentication mode. A missing document, or one that is not valid, means the defaults. Drive's manifest only has `GET` on `io.cozy.settings` today: the Drive PR adds a rule with `PUT` and `values: ["io.cozy.settings.notifications"]`.
- The keys follow the shape of ADR 077, one notification event per switch, prefixed by the app slug, with the frequency on the mail channel. They use the words of the stack's other events (`opened` and `downloaded` in `model/publiclink`, `created` and `updated` in `model/driveactivity` and #5362), as renaming them once ADR 077 has imported them needs a migration:

```json
{
  "mail": {
    "frequency": "instant",
    "events": {
      "drive.item.opened": true,
      "drive.item.downloaded": true,
      "drive.file.updated": false,
      "drive.file.created": false,
      "drive.folder.created": false
    }
  }
}
```

- `frequency` is `instant`, `daily` or `weekly`, and `instant` when the document is missing, as in the mockup of the dialog. ADR 077 has only `instant` and `daily`: `weekly` has to be added there.
- `PUT` takes the whole document with its revision, none for the first save, so a switch saved on change sends the five switches and the frequency. A stale revision gets `409 Conflict`: Drive sends a change once the previous one is saved. An unknown or missing key or frequency gets `422 Unprocessable Entity`.
- Migration to ADR 077: once cozy-stack can introspect its tokens for the service, Drive mounts the shared settings component against the service. The stack imports this document into it once, then keeps a copy of the person's Drive preferences from `com.twake.notifications.preferences.updated.v1`, as ADR 077 asks of the apps that send their own mails. The route then goes away. The document stays as that copy, written only from the event.

### 7. Delivery

- Instant: the flush job only writes the journal. It then schedules one `@in` mail job for the owner when documents are not mailed yet and no job is pending, even if it wrote none itself. The mail job mails these documents: one mail per shared item and action, as in the mockups ("Your shared folder {name} was accessed"), with one line per person. Its delay is `drive_activity.mail_window` in the context, 5 minutes by default. With the window of the journal (point 4), a mail leaves up to 10 minutes after the action.
- Daily and weekly: in the same conditions, the flush job schedules one `@at` job for the end of the period. It mails one digest of the documents not mailed yet, with one block per shared item: a counter per action, then the lines. An instance with no activity pays nothing. A daily sweep of every instance, as the drive usage reports do, would read instances that have nothing to send.
- A mail leaves out the rows whose switch was turned off since they were written.
- A document is marked once handled: the mail job reads the documents without a mark, sends the mails, then marks the documents with the actions it mailed. When unmarked documents remain at the end, it schedules the next job. This last check, those of the flush job and of the purge job, and the change of frequency take the same lock, so that no document is left without a job, or with the job of the previous frequency.
- The worker of the mail job sets `MaxExecCount` and `RetryDelay`, so that a failed job runs again a few minutes later. After the last attempt, the next flush schedules a new one, or the daily purge job when there is no new activity (point 4). When it failed between the mails and the marks, the mails are sent again: we prefer a mail sent twice to a lost one.
- A change of frequency deletes the pending job, and schedules the one of the new frequency when documents are waiting.
- The digest is sent at a fixed hour in the owner's time zone, the `tz` of the instance settings, or the stack's default one (`DefaultTimezone`) when it is not set. The hour is to settle during the implementation.
- Two templates in `assets/mails`, `sharing_activity` (instant) and `sharing_activity_digest`, mjml and text, with their strings translated in every file of `assets/locales`.
- The mail job composes the mails and sends them itself, as the expired link report does (`worker/mails/expired_link_report.go`), and not through the `sendmail` worker: `sendmail` cannot embed the avatars in the mail, and its message, with the names and emails, is stored in `io.cozy.jobs`, which apps can read. The notification center is left out for the same reason: it keeps the data of each mail in `io.cozy.notifications`, which apps can read and nothing purges. The job knows the answer of the SMTP server before it marks the documents, so a refused mail is sent again by the next attempt.
- The instant mail opens the shared item in Drive with a button and a link (`#/folder/<id>`, or `#/folder/<parent id>/file/<id>`), as `sharing-file-changed` does today.

### 8. The digest's CSV file

Not in the first version: the digest has no "Open CSV file" button and no "Open statistics file in Drive" block. The journal is then read by the stack only, and Drive needs no permission on `io.cozy.sharings.activity`. The per-link report and its CSV stay in the share modal.

### 9. `sharing-file-changed`

This mail covers the synchronized shares (`MaybeNotifyFileCreated`) and the files and folders added through a public link (`MaybeNotifyShareByLinkUpload`). While the new flag is off, both keep working as today. Once the flag is on for an instance:

- The one of the public links is not sent there: the "Files uploaded to my folders" and "Subfolders created" switches replace it. The defaults are the same for everyone, an instance of a context with `sharing_notifications.enabled` included: its owner is no longer told of these additions, unless they turn the two switches on.
- The one of the synchronized shares stays as today, where `sharing_notifications.enabled` is on, as the new notifications do not cover these shares (point 1). So the category, its template and the context setting stay.

### 10. Rollout

- Behind the flag `drive.sharing-activity.enabled`, off by default. Its name differs from the context setting `sharing_notifications.enabled` of the old mail (point 9). The preferences route does not depend on it. Drive shows the gear only with the flag. Without it, the stack counts nothing in Redis for the notifications, writes no journal and sends none of these mails. The shared drive digest and the Drive events do not depend on it: they keep their own settings.
- The preferences route and the capture of ADR 019 come first, independently, then the journal, then the mails, then Drive.

## Consequences

- An owner learns who opened, downloaded, changed or added what they share, in a shared drive or through a public link, by mail, as it happens or in a digest.
- A synchronized share sends none of the new notifications, and the activity still to mail does not follow an instance moved to another stack.
- Every action captured in a shared drive or through a public link costs a few single-key Redis commands. The flag is read first: from the instance, the flags of the Manager (in cache) or the config of the context when one of them sets it, else with one or two reads of the global settings in CouchDB. CouchDB is written per window with activity on a sharing or link, whatever the number of files read: the trigger and the job of the flush, one journal document, its mark and its deletion, then the trigger and the job of the mail when none is pending.
- The shared drive digest and the Drive events share the capture of ADR 019 with the notifications, instead of one hook per feature in each route. The public link events and the recents keep their own hooks for now.
- An owner who gets the `sharing-file-changed` mail today for the files and folders added through a public link stops getting it once the flag is on: "Files uploaded to my folders" and "Subfolders created", off by default, replace it. They still get the one of the synchronized shares.
- The activity in an organization drive notifies nobody.
- The per-link report and the mails can count the preview of a file differently (point 4).
- The preferences live in the stack until the common notifications service can serve Drive.

## Open questions

To settle during the implementation. Each one has a proposal, which applies unless someone objects.

1. When are the digests sent? Proposal: at 8:00, on Monday for the weekly one.
2. Does ADR 077 take a `weekly` mail frequency? Proposal: the stack keeps its own frequency until it does, and the migration of point 6 waits for it.
3. How many mails and lines can an owner get? Proposal: 50 lines per mail, and no other limit on the instant mails than the delay of point 7, which lets one visitor cause some every 5 minutes.
4. Does the per-link report also stop counting a preview as a download (point 4)? Proposal: not in this feature.
5. Do the automatic writes the recents skip (`isAutomaticWrite`: photo backup, konnector folders) count as "Files uploaded to my folders"? Proposal: no, as in the recents.
6. Does a large thumbnail count as an access? Proposal: no, as the links of the thumbnails are prepared for a whole listing. An image only viewed is then not counted, as the viewer shows its large thumbnail.
7. Are the rows of an item moved to the trash, or of a revoked sharing or link, dropped before the mail? Proposal: no, as the action did happen.
