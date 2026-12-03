# ADR: Treat the sharing mode as a boundary

## Status

Proposed

## Date

2026-12-03

## Context

A sharing works in one of two modes, set by the `drive` field of its `io.cozy.sharings` document:

- A [shared drive](../shared-drives.md) keeps its files on the owner's instance. A recipient gets a shortcut, and the stack proxies the recipient's requests to the owner with a drive token.
- A [synchronized share](../sharing-design.md) copies the documents to each recipient and keeps them in sync with triggers, sequence numbers and `io.cozy.shared`.

Both modes use the same document, invitation, members and routes. The code tells them apart with about 60 `if s.Drive` checks in `model/sharing` and `web/sharings`, each added where a bug showed it was needed. Since September, several fixes added a check that a handler had forgotten:

- the replication routes accepted documents for a drive;
- the end of the initial sync accepted a drive;
- a recipient leaving a shared drive could get a folder that only a synchronized share needs.

The replication routes still show the pattern: four handlers refuse a drive, but `_revs_diff`, `GET io.cozy.files/:id` and `reupload` don't check the mode. Every new route or function has to remember the check.

## Decision

Check the mode once, where a request comes in, and keep each mode's code apart behind that check.

1. **The mode never changes.** `drive` is set when the sharing is created, and an update that changes it is refused. A document without `drive` is a synchronized share, so existing documents need no migration.
2. **Each route group accepts one mode.**
   - Replication routes: synchronized shares only, except `PUT /sharings/:sharing-id/metadata`, which both modes use.
   - `/sharings/drives/:id/*`: drives only.
   - The other `/sharings/:sharing-id` routes (answer, members, groups, revocation, metadata, discovery) accept both modes.

   One middleware per group checks the mode. A test lists every `/sharings` route and fails when a route has no mode. Why: a forgotten check fails the build, instead of turning up later as a security fix.
3. **Each mode has its own setup and cleanup, behind one interface.** The invitation and membership protocol stays shared. See the [component model](#component-model).
4. **The fields of each mode are checked.**
   - Synchronized share only: a non-empty `triggers`, `initial_sync`, `initial_number_of_files_to_sync`.
   - Drive only: `drive_root_type`, `org_drive`, `drive_token` in the credentials.

   `cozy-stack check sharings` reports a sharing that has fields of the other mode. Why: a sharing left half set up or half cleaned up is found and repaired by the check, not reported by a user.

### Component model

```mermaid
flowchart TB
  subgraph core["Shared core: both modes"]
    sroutes["Shared routes<br/>answer, members, groups,<br/>revocation, metadata"]
    protocol["Sharing protocol<br/>io.cozy.sharings, members, groups,<br/>invitations, credentials, notifications"]
    pick{{"sharingMode<br/>picked by s.mode() from drive"}}
    check["cozy-stack check sharings"]
  end
  subgraph syncside["Synchronized share"]
    rroutes["Replication routes"]
    sgate["sync-only middleware"]
    replicator["Replicator<br/>bulk docs, files, initial sync"]
    smode["syncMode<br/>triggers, io.cozy.shared, sharing folder,<br/>sequence numbers, notes, Bitwarden"]
  end
  subgraph driveside["Shared drive"]
    droutes["Drive routes<br/>/sharings/drives/:id/*"]
    dgate["drive-only middleware"]
    proxy["Drive proxy<br/>files stay on the owner"]
    dmode["driveMode<br/>drive token, shortcut,<br/>organization drive rules"]
  end
  sroutes --> protocol --> pick
  check --> pick
  pick -->|no drive field| smode
  pick -->|drive: true| dmode
  rroutes --> sgate --> replicator
  droutes --> dgate --> proxy
```

The result is a shared core, one part per mode, and a small interface between them:

- **Shared core.** The `io.cozy.sharings` document, members, groups, invitations, credentials and the calls between stacks. The public operations stay methods of `Sharing`. They do the protocol part, then call the mode for the local setup or cleanup.
- **Mode middlewares.** There is one per route group. Each loads the sharing, refuses the other mode with the answer it gets today (403 on the replication routes, 404 "not a drive" on the drive routes), and passes the sharing to the handler. The replicator and the drive proxy are reached only through them.
- **`sharingMode`.** An unexported interface in `model/sharing`, with one implementation per mode. `s.mode()` picks it from `drive`:

  ```go
  type sharingMode interface {
      setupRecipient(inst *instance.Instance, s *Sharing) error
      setupMember(inst *instance.Instance, s *Sharing, m *Member) error
      cleanupMember(inst *instance.Instance, s *Sharing, m *Member) error
      cleanupSharing(inst *instance.Instance, s *Sharing) error
      cleanupRecipient(inst *instance.Instance, s *Sharing) error
      checkFields(s *Sharing) []map[string]interface{}
  }
  ```

  | Method | Takes the mode code out of |
  | --- | --- |
  | `setupRecipient` | `SetupReceiver`, `AcceptDrive`, `AddShortcut` |
  | `setupMember` | `Setup`, on the owner |
  | `cleanupMember` | `revokeMember`, `RevokeGroup`, `NotifyMemberRevocation` |
  | `cleanupSharing` | `revoke`, `NoMoreRecipient`, `deleteRevokedDriveSharing`, `revokeTrashed` on the owner |
  | `cleanupRecipient` | `RevokeRecipientBySelf`, `RevokeByNotification`, `revokeTrashed` on a recipient |
  | `checkFields` | `CheckSharings` |

  Rules that differ by mode go in that mode's implementation, such as notifying a drive member who has not accepted yet, or keeping an empty organization drive active.

Why an interface and not more `if s.Drive`: a step added to `sharingMode` doesn't build until both modes implement it, just as the route test catches a route with no mode. One interface, two implementations and one picker is the smallest model that gives this.

After the change, `drive` is still read directly by the middlewares, by `s.mode()`, and by code that only changes how a sharing is shown, opened or answered: titles, opening a file, effective access, and the refused address change of a drive member. None of that code sets anything up or cleans anything up.

### Options not taken

- **Keep adding checks where needed.** It costs nothing now, but it is how the fixes above happened.
- **A doctype or Go package per mode.** Both modes share members, invitations and the protocol between stacks. Splitting them needs a migration and breaks the shared code apart, with no change in behavior.
- **An enum for the mode, or exported types per mode.** Two modes fit in a bool, and the interface stays inside `model/sharing`. An organization drive is a kind of drive, not a third mode.

## Consequences

- Every new sharing route has to declare its mode, and the route test enforces this.
- The `if s.Drive` checks move into the route middlewares and `sharingMode`, over several PRs. Routes, payloads, documents and the calls between stacks stay the same.
- A reviewer can read one mode at a time.

## First change

Add the two route middlewares and the route test. Move the mode checks out of the replication handlers into the middleware. Test that a drive gets a 403 on every replication route, and that a synchronized share still gets the 404 "not a drive" on the drive routes.

This change is small and closes the bug class above. Recipient revocation already has one branch per mode on master.

## Open questions

- Nested shares ([ADR 001](001-adr-nested-shared-folders.md)): a file shared through a synchronized share inside a shared drive is handled by both modes. When the drive is revoked, which mode cleans up that file?
- [ADR 012](https://github.com/linagora/cozy-stack/pull/5146) moves members and their credentials to their own documents. Should `sharingMode` be written before or after it lands?
- A revocation that fails halfway: a synchronized share recipient deletes the owner's OAuth client first. If a later step fails, the owner's retry is refused, and `FixSharings` has no repair for it. This needs its own ADR.
