# ADR: Treat the sharing mode as a boundary

## Status

Accepted

## Date

2026-12-03

## Context

A sharing works in one of two modes, set by the `drive` field of its `io.cozy.sharings` document:

- A [shared drive](../shared-drives.md) keeps its files on the owner's instance. A recipient gets a shortcut, and the stack proxies the recipient's requests to the owner with a drive token.
- A [synchronized share](../sharing-design.md) copies the documents to each recipient and keeps them in sync with triggers, sequence numbers and `io.cozy.shared`.

Both modes use the same document, invitation, members and routes. The code tells them apart with about 60 `if s.Drive` checks in `model/sharing` and `web/sharings`, each added where a bug showed it was needed. Since October, several fixes added a check that a handler had forgotten:

- the replication routes accepted documents for a drive;
- the end of the initial sync accepted a drive;
- a recipient leaving a shared drive could get a folder that only a synchronized share needs.

The replication routes still show the pattern: four handlers refuse a drive, but `_revs_diff`, `GET io.cozy.files/:id` and `reupload` don't check the mode. Every new route or function has to remember the check.

## Decision

Check the mode where a request or a job comes in, and keep each mode's code apart behind that check.

1. **The mode never changes.** `drive` is set when the sharing is created. The only path that can change it today is the conflict branch of `CreateRequest`: a second `PUT /sharings/:sharing-id` replaces a pending recipient document. That branch refuses an update with a different `drive`. A document without `drive` is a synchronized share, so existing documents need no migration.
2. **Every entry point checks the mode.**
   - Replication routes: synchronized shares only, except `PUT /sharings/:sharing-id/metadata`, which both modes use. A wrapper around their handlers checks this.
   - Drive routes (`/sharings/drives/:id/*`): drives only. They already check it in `proxy`, `Ws` and `AcceptSharedDrive`, and keep their answers. `POST /sharings/drives/move` is a drive route too: it takes its sharings in the body and checks them in `checkSharedDrivePermission`.
   - The other `/sharings/:sharing-id` routes (answer, members, groups, revocation, metadata, discovery) accept both modes. A few `/sharings` routes have no sharing to check, such as `POST /` and `GET /news`.
   - The authorize pages of a recipient (`GET` and `POST /auth/authorize/sharing`, `GET /auth/authorize/sharing/:sharing-id/cancel`) accept both modes.
   - Paths that skip the routes check the mode too: `Replicate`, `Upload` and `HandleFileUpload` refuse a drive, which covers the jobs and the same-stack upload, and the same-stack branch of the drive proxy checks `Drive` on the owner's sharing.

   A test keeps a table of the `/sharings` routes in four classes: sync, drive, both and no sharing. It ignores Echo's `RouteNotFound` entries and fails when a route is missing from the table. For each sync or drive route, it sends a request with a sharing of the other mode and expects a refusal, so the table can't drift from the checks actually in place. A route put in "both" or "no sharing" is not tested this way: the reviewer checks its class. Why: a forgotten check fails the build, instead of turning up later as a security fix.
3. **Each mode has its own setup and cleanup, behind one interface.** The invitation and membership protocol stays shared. See the [component model](#component-model).
4. **The fields of each mode are checked.**
   - Synchronized share only: a non-empty `triggers`.
   - Drive only: `drive_root_type`, `org_drive`, `drive_token` in the credentials.

   `cozy-stack check sharings` reports a sharing that has fields of the other mode. Why: a sharing left half set up or half cleaned up is reported by the check, not by a user. `initial_sync` and `initial_number_of_files_to_sync` stay out of it: drive recipients set them today and never clear them.
5. **The permission docs of a sharing are their own part of the shared core.** Both modes use them, so they belong to neither mode. One place in `model/sharing` creates, reads and revokes them, and the modes call it from their setup and cleanup. See [sharing permissions](#component-model).

### Component model

```mermaid
flowchart TB
  subgraph core["Shared core: both modes"]
    sroutes["Shared routes<br/>answer, members, groups,<br/>revocation, metadata"]
    protocol["Sharing protocol<br/>io.cozy.sharings, members, groups,<br/>invitations, credentials, notifications"]
    pick{{"sharingMode<br/>picked by s.mode() from drive"}}
    check["cozy-stack check sharings"]
    perms["Sharing permissions<br/>share-preview and share-interact codes,<br/>links made in a drive"]
  end
  subgraph syncside["Synchronized share"]
    rroutes["Replication routes"]
    sgate["sync-only wrapper<br/>after the permission check"]
    jobs["Replicate and upload jobs,<br/>same-stack upload"]
    replicator["Replicator<br/>refuses a drive"]
    smode["syncMode<br/>triggers, io.cozy.shared, sharing folder,<br/>sequence numbers, notes, Bitwarden"]
  end
  subgraph driveside["Shared drive"]
    droutes["Drive routes<br/>/sharings/drives/:id/*"]
    proxy["Drive proxy, Ws, accept<br/>refuse a synchronized share"]
    dmode["driveMode<br/>drive token, shortcut,<br/>organization drive rules"]
  end
  sroutes --> protocol --> pick
  check --> pick
  pick -->|no drive field| smode
  pick -->|drive: true| dmode
  smode --> perms
  dmode --> perms
  rroutes --> sgate --> replicator
  jobs --> replicator
  droutes --> proxy
```

The result is a shared core, one part per mode, and a small interface between them:

- **Shared core.** The `io.cozy.sharings` document, members, groups, invitations, credentials and the calls between stacks. The public operations stay methods of `Sharing`. They do the protocol part, then call the mode for the local setup or cleanup.
- **Sharing permissions.** The `io.cozy.permissions` docs of a sharing:
  - `share-preview`: one doc per sharing, with a code per member. It opens the preview page, finds the member on the discovery page, and opens a file of a drive or a synchronized share.
  - `share-interact`: one doc per sharing, with a code per member. It is the drive token of a drive, and opens notes and apps in a synchronized share.
  - `share` (links) made on a file of a drive through `/sharings/drives/:id/permissions`, with the drive's rules: read-only members make read-only links, and a file has one link at most.

  Today this code is spread over `model/sharing` (create a code for a member, find the member of a code, remove a member's codes, expire the docs on revocation), `web/middlewares` (refuse the code of a revoked member) and the token type checks of `web/permissions` and `web/sharings`. It moves to one place in `model/sharing`. `cleanupMember` and `cleanupSharing` call it, and a mode adds no permission code of its own.
- **Mode checks.**
  - The sync-only wrapper runs after the permission middlewares, so a caller without a valid token can't tell a drive from a missing sharing. It also gives the sharing it loaded to the handler, so the handlers don't read it again.
  - The drive routes keep their checks in `proxy`, `Ws` and `AcceptSharedDrive`, with today's answers.
  - The replicator's entry functions refuse a drive, for the jobs and the same-stack upload that skip the routes.
- **`sharingMode`.** An unexported interface in `model/sharing`, with one implementation per mode. `s.mode()` picks it from `drive`:

  ```go
  type sharingMode interface {
      setupRecipient(inst *instance.Instance, s *Sharing) error
      setupMember(inst *instance.Instance, s *Sharing, m *Member)
      cleanupMember(inst *instance.Instance, s *Sharing, m *Member, c *Credentials) error
      revocationToken(inst *instance.Instance, s *Sharing, m *Member, c *Credentials) (string, error)
      cleanupSharing(inst *instance.Instance, s *Sharing) error
      cleanupRecipient(inst *instance.Instance, s *Sharing) (shortcutCleared bool, err error)
      cleanupRecipientFiles(inst *instance.Instance, s *Sharing)
      check(inst *instance.Instance, s *Sharing, skipFSConsistency bool) ([]map[string]interface{}, error)
  }
  ```

  | Method | Takes the mode code out of |
  | --- | --- |
  | `setupRecipient` | `SetupReceiver` |
  | `setupMember` | `Setup`, on the owner. It runs in a goroutine and logs its errors |
  | `cleanupMember` | `revokeMember` |
  | `revocationToken` | `NotifyMemberRevocation` |
  | `cleanupSharing` | `NoMoreRecipient` |
  | `cleanupRecipient` | `RevokeByNotification` |
  | `cleanupRecipientFiles` | `RevokeRecipientBySelf`. A failure is logged here, and stops the revocation in `cleanupRecipient` |
  | `check` | `CheckSharings`, with `checkDriveOwnerRoot` and `checkDriveMemberConsistency` |

  Each branch moved as it was, so the existing tests prove that nothing changed. Some code that reads `drive` did not move, because moving it would change a behaviour:

  - `AcceptDrive` and `AddShortcut`: the shortcut of a drive is created before the recipient's setup.
  - `RevokeGroup`, `revokeTrashed`, and the call to `deleteRevokedDriveSharing` in `revoke`.
  - The steps that both modes run today, even when they only matter to a synchronized share.

  Rules that differ by mode go in that mode's implementation, such as notifying a drive member who has not accepted yet, or keeping an empty organization drive active.

Why an interface and not more `if s.Drive`: a step added to `sharingMode` doesn't build until both modes implement it, just as the route test catches a route with no mode. One interface, two implementations and one picker is the smallest model that gives this.

After the change, `drive` is still read directly by the mode checks and `s.mode()`. It is also read by code that only changes how a sharing is shown or opened (titles, opening a file, effective access), and by protocol and permission rules that differ by mode:

- the drive token sent with an invitation (`CreateSharingRequest`);
- delegated recipient additions and read-only changes;
- the refused address change of a drive member.

These rules stay in the shared core, because they are part of the protocol and its permissions, not of a mode's setup or cleanup.

### Options not taken

- **Keep adding checks where needed.** It costs nothing now, but it is how the fixes above happened.
- **A doctype or Go package per mode.** Both modes share members, invitations and the protocol between stacks. Splitting them needs a migration and breaks the shared code apart, with no change in behavior.
- **An enum for the mode, or exported types per mode.** Two modes fit in a bool, and the interface stays inside `model/sharing`. An organization drive is a kind of drive, not a third mode.

## Consequences

- Every new sharing route has to be in the route test's table, with its mode.
- The `if s.Drive` checks move into the mode checks and `sharingMode`, over several PRs. Routes, payloads, documents and the calls between stacks stay the same.
- A reviewer can read one mode at a time.
- A new kind of code or link for a sharing goes in the sharing permissions part, not in a mode.

## First change

Add the sync-only wrapper on the replication routes, and the route test. Move the mode checks of the replication handlers into the wrapper.

Make `AskReupload` skip drives. Today it asks the other member to reupload every sharing with files, drives included. A stack that is not upgraded yet still gets a 403 for its drives, which it only logs.

Test that a drive gets a 403 on every replication route except `PUT /sharings/:sharing-id/metadata`, which still answers 204, and that the drive routes keep their answers for a synchronized share.

This closes the route part of the bug class above. Recipient revocation already has one branch per mode on master.

## Second change

Check the mode on the paths that skip the routes. `Replicate`, `Upload` and `HandleFileUpload` refuse a drive, and the same-stack branch of the drive proxy checks `Drive` on the owner's sharing. Refuse a change of `drive` in the conflict branch of `CreateRequest`.

Then move the setup and cleanup into `sharingMode`, over several PRs, and the permission docs of a sharing into their own part.

## Open questions

- Nested shares ([ADR 001](001-adr-nested-shared-folders.md)): a file shared through a synchronized share inside a shared drive is handled by both modes. When the drive is revoked, which mode cleans up that file?
- [ADR 012](https://github.com/linagora/cozy-stack/pull/5146) moves members and their credentials to their own documents. Should `sharingMode` be written before or after it lands?
- A revocation that fails halfway: a synchronized share recipient deletes the owner's OAuth client first. If a later step fails, the owner's retry is refused, and `FixSharings` has no repair for it. This needs its own ADR.
