# ADR: Open external documents from Drive without copying them into Cozy

**Status:** Proposed

**Date:** 2026-12-03

## Summary

**Problem:** Alice writes a report in Docs and keeps its figures in Grist. She wants to file both documents in the same Drive folder without keeping two copies or giving either app administrator access to Cozy Stack.

**Proposal:** Drive shows a native file called a *pointer* for each external document. Stack stores the entry, not the content. Opening the report takes Alice to Docs; opening the figures would take her to Grist. Each app decides whether she can read or edit its document.

**Decision requested:** Should Cozy Stack adopt, for external apps, the approach of the Docs–Drive lab: one set of commands and events, with the rules below, for both personal and shared drives?

Docs is the first integration. Grist illustrates the test for the design: adding a second app should require configuration and an adapter for that app, not new app-specific code in Drive or Stack. Drive offers the same actions for both. The adapter translates them into the app's own operations and permission checks. The examples below use Docs.

Accepting this ADR does **not** activate the integration.

**What changes for the service?** The existing Docs service can keep using its messages. For example, Stack can protect the document ID without changing how it sends it. But the service cannot yet confirm a particular move after a timeout. The [rollout rules](#how-the-first-rollout-works) distinguish compatible additions from actions that need both sides to change.

## Terms

- **Docs**: the external app. It stores the document and decides who can read or edit it.
- **Stack**: Cozy Stack. It stores the Drive entry and decides who can see it.
- **Pointer**: a Drive entry that identifies the external app and the document ID assigned by that app.
- **`twake-docs-side-service`**: the service that translates changes in Docs into requests to Stack and vice versa.
- **Provisional move**: a move shown in Drive while Docs has not yet confirmed the access change it requires.

## Who controls what

| | Stack | External app (e.g. Docs) |
| --- | :---: | :---: |
| Stores the entry identifier, display label and placement in Drive | ✓ | |
| Decides who can see the entry in Drive | ✓ | |
| Controls the document title and content | | ✓ |
| Place of the document in the app's hierarchy | | ✓ |
| Rights on the document | | ✓ |

Consequences:

- A personal pointer may show your role in Docs. This label does not grant access. A shared drive uses the same pointer for everyone, so it shows no Docs role.
- Removing the pointer itself does not delete the document. Drive will not offer a separate action to permanently delete the document in Docs.
- Drive does not offer downloads or file version history for Docs pointers. The other applicable Drive actions must work, including creating, copying, renaming, moving, trashing and restoring. A copy stays pending until Docs creates a distinct document and `twake-docs-side-service` associates it with the copied entry.
- Ordinary Drive files do not change: they are still stored, opened and shared as before, without Docs.

In the lab, when the document owner trashes a pointer from Drive, the document moves to the Docs trash. Restoring it brings back the same document. The lab's documented rule for emptying the Drive trash is to remove only the pointer, not the document in the Docs trash.

## Adding another app

The lab lists allowed pointer file types (MIME types) in `pointers.mimes`, but two installed apps could declare the same type. We propose that the operator map each pointer MIME type to exactly one app identifier (slug) in Stack's configuration. To add Grist, the operator maps its pointer type to Grist's slug, deploys the Grist adapter and configures its broker permissions separately.

Stack exposes this mapping to Drive. For a Grist pointer, Drive uses only the designated app's icon and the opening route declared for that MIME type in its manifest's `pointers` section. Drive inserts the document's external ID into that route. If the mapping is missing, the app is not installed or its manifest has no matching opening route, Drive does not open the pointer or pass the ID to another app.

Renaming or copying a pointer must preserve its MIME type and the app that opens it. Stack rejects a rename or a named copy if the proposed name would change the pointer's type. For example, Alice can rename a Docs pointer from `Report` to `Annual report`, but Stack rejects `Report.txt` because Stack would classify it as plain text.

## How twake-docs-side-service works

`twake-docs-side-service` implements the rules specific to Docs so Stack does not need to understand the Docs permissions model. It has no database of its own.

```mermaid
flowchart LR
    Drive -->|File actions| Stack
    Stack -->|Drive events| MQ[RabbitMQ]
    MQ -->|Drive and Docs events| Service[twake-docs-side-service]
    Docs -->|Document and access events| MQ
    Service -->|Read state or request changes over HTTP| Docs
    Service -->|Pointer commands| MQ
    MQ -->|Pointer commands| Stack
```

- **From Docs to Drive.** When someone creates, renames or shares a document, the service reads the current state from Docs and asks Stack to create, update or remove the corresponding pointers.
- **From Drive to Docs.** Stack reports what happened to a pointer and who acted. The service determines whether to request a change in Docs on that person's behalf. For example, copying a pointer requires a new document in Docs. An event is not permission to make that change, nor proof that a command succeeded.
- **Shared drives.** When a pointer enters a shared drive or someone joins, leaves or changes roles, the service asks Docs to update access. Before requesting new or broader access, it must ask the Stack that owns the drive for the current members and their roles. Even a recent move event can list someone who has since left. If the owner cannot confirm the current roles, the service defers the grant. Docs decides which rights each person retains. The service does not change who belongs to the drive.
- **Periodic checks.** The service refreshes membership-based access and asks Stack to rebuild personal listings from current Docs permissions. This does not depend on receiving every event in order. Personal repair skips shared-drive entries and copies awaiting a new document.

## In a personal drive

Alice can read *Team budget* in Docs. In the pilot, she finds an entry named *Team budget* in her personal Drive. Opening it takes her to the document in Docs, not to a file download from Stack.

Alice's explicit choice of folder takes precedence. If she has not chosen a destination for a new personal pointer, Stack finds or creates the app's [magic folder](../files.md#magic-folders) on demand. For example, Docs defaults to `/Docs` and Grist could default to `/Grist`. Only the pointer goes there. The default is not a reason to move an existing pointer out of Alice's chosen folder.

The app declares its magic folder in its manifest, with a default name and optional translations in `locales`. Stack uses the personal drive owner's language when creating the folder, falling back to the default name if no translation is available. Only Stack manages the reference that identifies the folder for that app. Changing language does not rename the folder or create another one.

Automatic placement must not expose the pointer or grant anyone else access to the document. Each time Stack needs a default destination, it checks that the magic folder is outside any shared drive and that neither the folder nor any of its parents is shared. A rename or move within private space keeps the reference.

If Stack finds that the folder is no longer private, it removes only the reference, leaving the folder and its contents in place. With no reference, Stack creates a new private magic folder at the root of Alice's personal drive. It never reuses a folder just because its name matches. If `/Docs` is already taken, Stack chooses an available name.

The lab uses a configurable folder name instead. The manifest declaration and localized magic folder are part of this proposal.

Docs checks Alice's current rights on every open. If her access was revoked a minute ago, Docs refuses to open the document, even if Drive still lists the title.

**Seeing the title does not grant access.** Like other native files, a pointer and its title are visible to people who can see that entry under normal Drive permissions, including existing Drive sharing. The proposal accepts that they may see the title even if Docs denies them access to the document.

Docs handles individual document sharing. Drive can offer a Share action that opens the Docs sharing dialog, but Stack must reject a pointer as the root of a single-file shared drive. This keeps individual sharing in Docs without changing how people share folders or ordinary files in Drive.

## In a shared drive

Bob moves the *Team budget* entry into the Finance shared drive.

- **Stack checks the move.** Bob must be allowed to remove the entry from its source and to add it to the exact destination, with the owners of those locations where applicable. The instance that owns a shared drive owns its entries and its membership, not the instances of its members.
- **Moving the entry grants nothing by itself.** Carol, a Finance member, does not get access to the document just because Bob moved the entry there. Only Docs can grant that access. Likewise, a move or a removal does not on its own revoke access or delete a document.

Use the lab's rules as the starting point for access changes requested from Drive. For example, Docs can grant access based on a shared drive's accepted members and their reader or editor roles.

Docs tracks the source of each shared-drive grant, as it already does in the pilot. The side service synchronizes membership changes. Docs computes the effective role from all applicable grants and preserves independent access when a member leaves a shared drive.

### What if Docs refuses the move?

If Bob's move requires an access change in Docs, Stack sets `pending` in the pointer's metadata and publishes the move event. This flag is the only status Drive needs from Stack. How Drive presents it is a separate frontend decision. Until Docs confirms the move, Stack must not reveal the entry or its title to anyone who would gain access through the move. Hiding it in Drive alone is not enough.

`twake-docs-side-service` asks Docs to change access for Finance members.

- **Docs accepts.** Once Stack receives confirmation, it clears `pending` and Drive can show the completed move.
- **Docs refuses.** The service asks Stack to move the pointer back. Stack corrects the stored placement without undoing a newer change. Drive refreshes both listings, including after a reconnect.
- **The request times out.** Docs may already have applied the change. The move stays pending until the service can establish the outcome. A timeout is not a refusal.

[Appendix A](#appendix-a-recovering-from-incomplete-operations) explains how to retry a failed correction and what to do if the original folder is gone.

## How the first rollout works

**Proof of concept.** The Docs lab already handles some refusals, such as a rejected move, and supports retries and manual replay. It can run without `pending`. A successful demonstration does not prove that Drive and Docs stay consistent after a refusal or a timeout.

**Keep the existing messages.** Document the wire format once in the [RabbitMQ reference](../rabbitmq.md). The baseline is what the current service sends and understands, not a claim that Stack implements it all. Stack already publishes pointer trash and restore events on the shared `activity` exchange ([#5720](https://github.com/linagora/cozy-stack/pull/5720)). It reads the document ID from the protected `pointer` field and sends it as `metadata.externalId`. The service also understands an event reporting a pointer it asked Stack to create and a refusal of a stale command. Stack still needs to send both.

**Extend without breaking older senders.** Add optional fields where possible. For example, Stack checks `expectedRev` whenever supplied, without a feature flag. Older commands remain valid without it, but its absence is not evidence that a write is safe. The appendices propose further extensions: [look up a pointer](#existing-commands-and-proposed-safeguards) with `drive.pointer.describe` after a missed event and [verify that a role was read after the pointer became personal again](#when-a-command-arrives-after-a-user-move). Neither is available in the current service.

**Enable `pending` and confirmation together.** In both personal and shared drives, an action that requires a change in Docs must stay disabled in production until Stack can mark the entry `pending` and both systems can recover the same attempt after an interruption. The service must explicitly confirm or correct that attempt. Drive may show the move to the person who made it, but must not expose the title to new viewers or report success before confirmation. Actions that only change Drive need no confirmation from Docs.

**Why use RabbitMQ for Stack?** The proposal keeps the lab's message-based interface for Stack.

A scoped HTTP API on Stack would let us authenticate each request and return a result for each item. It would also require a new cross-instance API, credentials, and a reachable Stack for each request. With RabbitMQ, we must limit the service's privileges and verify what actually changed.

**Unreliable delivery.** Messages can arrive twice, out of order, or not at all. The pilot runs several replicas of the service. Docs and Stack use timestamps to reject older updates, but these checks do not order every user action. Each replica must tolerate duplicate deliveries. Run the nightly reconciliation once as a scheduled job, not once per replica. It rereads current state to repair personal entries. The nightly schedule does not guarantee a maximum synchronization delay. The implementation determines how much to scan per run and how to batch the work. It never justifies delaying a revocation in Docs.

## Conditions for enabling actions in production

1. **Restricted service account.** Give `twake-docs-side-service` its own broker credentials, and limit what it can send and receive to the intended deployment. On a shared deployment, Stack enforces which apps, pointer file types and instances the service may act on. An app name in a message does not authenticate its sender.
2. **Restricted events.** Verify who may publish and receive events on `activity` and which fields they need. The first rollout does not isolate transport by organization ([#5716](https://github.com/linagora/cozy-stack/issues/5716)). Do not enable actions that require that isolation. Restrict routing, retention and logging of titles, member identities, evidence of who acted, and recovery data.
3. **Explicit activation and measurement.** Enable commands and events explicitly for known participants before exposing the UI. Measure missed writes, retries, queue delay, differences found during repair, and stale titles. Test actual access and revocation in Docs separately.
4. **No early success.** Drive can report which files or folders Stack moved. That does not mean Docs accepted the access changes. For each pointer that needs a change in Docs, Drive must wait for both systems to confirm their part before showing that change as complete. Verify recovery from an interruption before enabling the action; the current implementation does not guarantee it.
5. **Access changes from Drive.** Before enabling an action, verify who may request the change and who may authorize it in Docs under the lab's rules, including across organizations if applicable. Stack must identify who actually performed the action. If it cannot, the service must not request a change to Docs permissions on the strength of that action.
6. **Pending entries.** Verify that replacing a pointer's metadata through the ordinary file API cannot set or clear `pending`. While a move is pending, verify that a destination member who had no prior access cannot discover the entry or its title through direct reads, folder listings, search, change feeds or realtime notifications.
7. **Legacy folder sharing.** Before enabling pointer writes, verify that recipients receive neither the pointer nor its title or external ID through Cozy-to-Cozy replication. Test both a pointer already in the folder when sharing starts and one added or renamed later. Then have a recipient with write access move a folder containing a regular file and a pointer into the share. Verify that the owner and other members receive the regular file, but the pointer, its title and its external ID stay on the recipient’s instance.

## Open question: how should Desktop open a pointer?

Desktop synchronizes pointers because they are `io.cozy.files` entries. One option is to use a dedicated file extension, as Cozy Notes does with `.cozy-note`. Desktop could then show a distinct icon and open the document in the browser without downloading its contents. A `.url` shortcut would only work reliably on Windows. The local file format and opening behavior remain undecided.

## Out of scope

This proposal does not:

- guarantee moves or copies between Stacks;
- introduce a feed of all file changes;
- change organization-drive provisioning or activity digests;
- port the earlier Docs/Drive interface or migrate its data.

## Appendix A: Recovering from incomplete operations

### Who handles rollback?

Stack and Docs cannot commit a change together. For actions that need both systems, Stack marks the provisional entry with a `pending` field in its metadata. Only Stack can set or clear `pending`. Ordinary writes must preserve it even when replacing all other metadata. Stack clears it when Docs confirms the action or Stack completes the correction. Drive-only changes need no confirmation from Docs.

When Docs refuses an action, `twake-docs-side-service` sends Stack a command to correct the entry. For example, it asks Stack to move a pointer back after a refused move, trash a copy that Docs refused to create, or restore a pointer after a refused trash operation.

### What if processing fails?

The service retries transient failures. If retries run out, RabbitMQ keeps the failed message in the service's **dead-letter queue (DLQ)**. Once the cause is fixed, an operator can replay the message. This runs the handler again, including sending the correction if it is still needed. Putting a message in the queue does not itself undo a change.

**If Stack crashes before publication, there is nothing to replay.** In the same write that sets `pending`, Stack records a unique attempt ID and enough protected context to retry or correct that action, including the original placement for a move. These details are not part of the public file metadata.

Stack periodically looks for stale pending actions in both personal and shared drives and resends them to the service with the same attempt ID. This also covers a discarded correction. The scan includes the trash. Neither manual nor automatic cleanup may discard an unresolved attempt or the data needed to restore the pointer. The service checks the outcome with Docs before confirming, correcting or retrying the same attempt. If the outcome remains unknown, the entry stays pending. Stack only accepts a confirmation or correction for the current attempt. This check is separate from nightly personal reconciliation and does not require a separate rollback service.

**A member removed or made read-only.** Revoking the last member can delete the drive. `drive.sharing.describe` then reports that the drive has ended, with no members, but only when the service asks. So before Stack revokes an accepted member of a drive, or makes them read-only, it writes a private record of each event it will send. This applies to every drive the instance owns, even one without pointers: a pointer may have left it before the member does. If it cannot write the record, it refuses the change. The record outlives the drive. Stack resends the event until RabbitMQ confirms it. When the drive says otherwise by then, Stack drops an update, and sends the member's current role instead of a removal when the member is back. That confirmation does not prove that Docs applied the change: from there, the retries and the DLQ above apply.

**Candidate implementation ([#5768](https://github.com/linagora/cozy-stack/pull/5768)):** With `pointers.member_events` on, Stack keeps the record in `io.cozy.pointers.syncs`. It checks the record after 10 minutes, then at intervals that double up to 4 hours, and once a day. It reports a revocation even if the owner no longer has the app. Trashing the shared folder is not refused when the record cannot be written: Stack only logs the failure, and the member keeps their access in Docs.

When automatic recovery fails, the operations team investigates using existing logs and replays queued messages where appropriate. The first rollout adds no dedicated administration interface.

### Applying a correction safely

- **Unknown result.** Keep `pending` until a reply or a check with Docs establishes the outcome of that attempt. Never retry an uncertain create or copy as a new action.
- **Newer changes.** Each system must check at write time that the operation is still current. Otherwise use current state, not an old snapshot. Never restore revoked rights or remove unrelated grants. This applies to routine synchronization too, not just rollback.
- **Original folder unavailable.** Remove the rejected placement if the move is still current. Return the pointer only if current permissions allow it without widening visibility. Stack may recreate a confirmed deleted folder under its original parent only under the same conditions and with permission to create it. A failed check or lost access is not proof of deletion. If the original folder cannot be restored, Stack may return a previously personal pointer to its owner's private magic folder (for example, `/Docs`) only if the owner still has access in Docs and the personal entry is still permitted. This fallback does not turn a shared-drive entry into a personal one. If no safe placement is possible, keep the pointer out of unapproved listings and retain the details needed for assisted repair. A pointer moved with its folder to another instance and refused comes back flat, under a free name, at the root of the closest drive it left. Everyone who can read that root could already read the folder. If that root is gone (moved with the folder, revoked or in the trash), Stack does not climb to the drive above and the pointer stays where it arrived.

### When only some documents move

Suppose Bob moves a folder into Finance. Docs accepts the access change for eight documents and refuses it for two. `twake-docs-side-service` handles each document independently and asks Stack to correct only the two rejected placements. The other eight stay in Finance.

Stack publishes each correction as a real-time update. Drive does not need a separate summary of the results from Docs.

A correction changes stored state, not just what the initiating user sees:

- When connected, Drive must refresh both affected listings.
- On reconnect or reload, Drive must reread the current permitted listings, including each pointer's `pending` flag, even if every update was missed.
- Once Drive learns that access to a folder is gone, it must stop showing the folder's cached contents.

### When a command arrives after a user move

While Alice's document is in a shared drive, the service reads Docs and sends `remove` for the redundant personal pointer. Before Stack applies it, Alice moves the document into her personal `/Budget` folder. Deleting that entry and later recreating it in `/Docs` would recover the link but lose Alice's choice.

The service sends the time it read the source state (`asOf`), not the time it sent or retried the command. When the source provides comparable, increasing revisions for the same data, the service sends them and Stack compares source revisions first. An older revision must not win just because one replica's clock runs ahead. Without comparable revisions, Stack falls back to `asOf`, which cannot reliably order reads across unsynchronized replicas. Neither value detects Alice's edits in Drive.

- **Direct changes.** Before deciding to remove or move an existing pointer, the service reads its Stack revision (`_rev`) and sends it as `expectedRev` with `remove` or a targeted `ensure`. CouchDB must apply the write only against that revision. Any intervening write, even a rename or metadata update, changes the revision.
- **Removals during `sync`.** A pointer missing from the list has no `expectedRev` in the command. When a command updates a pointer, Stack uses the same timestamp for the last applied command and `cozyMetadata.updatedAt` in that write. During `sync`, Stack refuses removal if `cozyMetadata.updatedAt` is strictly later than the recorded command time or if it cannot establish that removal is safe. Equal timestamps do not count as a later edit. If removal is safe, Stack removes only the revision it checked.
- **Parent folder moves.** Alice can move a folder from Finance into her personal drive without changing a pointer's revision or timestamp. The pointer was absent from the personal list because it was in Finance when the service built the list. If Stack cannot establish that the pointer's placement has remained unchanged since then, it must skip the `sync` removal and report the pointer to the service.
- **Duplicates and out-of-order commands.** A matching title does not prove that Stack has already processed a command. Stack records the accepted source revision when available and the corresponding `asOf`, even when the visible state is unchanged. It rejects older updates. For example, if Alice renames A to B and back to A, accepting the newer `ensure(A)` must prevent a delayed `ensure(B)` from restoring B. A known exact replay needs no write. If two updates conflict at the same source revision (or the same `asOf` without comparable revisions), Stack refuses the conflicting update.

The title belongs to the document, but the displayed role depends on the person. For a personal pointer, Stack tracks the title and role separately, whether it compares source revisions or `asOf` times. A title correction leaves both the role and its version untouched. If a delayed command carries an outdated title but a newer role, Stack ignores the title and applies the role.

A shared-drive pointer stores the title and its version, but no personal role or role version. Stack removes both role fields before the first shared read, whether someone moves the pointer into a shared drive or turns an existing folder into a shared drive without moving its contents.

When the pointer becomes personal again, Stack leaves the role unset until the service reads the person’s current role from Docs for that transition. Before comparing versions, Stack must verify that the role in `ensure` or in a `sync` entry (`Wanted.Role`) comes from a read made since the pointer became personal again. If it cannot verify this, it must not apply that role. A higher Docs revision does not identify a change of folder scope in Drive. A later `asOf` is not proof either: a replica’s clock can run ahead.

To settle a title conflict, the service gets the exact pointer's `_rev` from `drive.pointer.describe`, then rereads Docs. Since `describe` omits the title, the service always sends Stack the freshly read title, its source revision if available and `asOf`. It identifies the original conflict and sets `expectedRev` to the `_rev` it just read.

At write time, Stack refuses the correction if `_rev` has changed or the original conflict is no longer current. The service must then reassess the current state. Otherwise Stack compares the fresh version as above: it rejects older versions and records newer ones even if the title is unchanged. Only at the same version can the correction break a tie in favor of the title from Docs. If Stack already has both that version and that title, it skips the write.

Otherwise, on a revision conflict or unsafe removal, Stack skips and logs only that item, tells the service which operation it refused and why, then continues with the batch. The refusal neither retries the batch nor sends it to the DLQ. The service checks the pointer's current location in Stack and the current permissions in Docs, then sends a fresh targeted command only if the change is still needed. It must preserve Alice's chosen folder while current permissions still justify the entry. For a targeted `remove`, a `sync` removal or an `ensure` that moves an existing pointer, the placement check must hold through the write. Checking the parents once and then writing against `_rev` alone is not enough.

This feedback matters for shared drives because nightly reconciliation only repairs personal entries. Suppose Bob loses access in Docs and renames a pointer in Finance before Stack applies `remove`. If Stack refuses the stale removal, the service checks Docs again. If the pointer still needs to be removed, the service sends a new `remove` for it. Bob's loss of access in Docs takes effect independently of this cleanup.

**Candidate implementation ([#5464](https://github.com/linagora/cozy-stack/pull/5464)):** Stack compares `asOf` with the source read time of the last applied command. A person's edit does not advance that timestamp. Stack also checks for later file changes when removing pointers during `sync`, but not for a direct `remove`. That candidate sends no per-item result. The current service already handles `stale` refusals by rereading Docs, but this alone cannot tell it whether Alice moved the pointer.

**Before activation:** Stack must also protect a direct `remove` against later file changes and report refused operations to the service as described above.

### Verifying shared-drive membership

The pilot uses a timestamped member list in the move event to avoid a lookup on every move. This can help avoid removing then restoring access for someone in both drives, but it exposes more identities to event recipients. Restrict distribution of that list.

Under this proposal, before asking Docs to grant access or upgrade a reader to an editor, the service must request current membership and roles from the drive owner via `drive.sharing.describe` and use the owner's reply, not the event's list. This also applies during reconciliation. Give each lookup a fresh request ID. The owner must echo it. Accept only the expected owner's reply for that drive and outstanding request. If the reply is missing, incomplete or stale, defer the grant. Unknown membership does not mean the drive is empty or deleted. This extra lookup does not make the check and the update in Docs atomic.

## Appendix B: Implementation reference and checks

[#5464](https://github.com/linagora/cozy-stack/pull/5464) is a candidate implementation, not an approval of the design. The [reviewed revision](https://github.com/linagora/cozy-stack/blob/5f3eadfc9aeddf1527b3b6205e41febc7fcfb092/docs/rabbitmq.md#pointers) describes that candidate only. The earlier Docs–Drive prototype does not validate that revision: check the exact versions proposed for each rollout. The first rollout needs commands and events for eligible entries in both kinds of drive. Shared writes must identify the exact target. Review membership and link events separately; enable them only if an action needs them and they meet the disclosure rules above.

### Existing commands and proposed safeguards

`twake-docs-side-service` sends two RabbitMQ commands to Stack in the candidate implementation.

**`drive.pointer.batch`** asks Stack to apply up to 200 operations to Drive pointers. Each item specifies one of the following operations. The current implementation in #5464 sends no reply. This proposal requires Stack to report refused operations to the service, not to confirm every successful item. Silence is not proof of success and cannot clear `pending`.

| Operation | What Stack does |
| --- | --- |
| `ensure` | Create or update a pointer. Use the same operation to rename it, move it to a specified folder or update the displayed role on a personal pointer. Set `onlyIfExists` to avoid creating a missing pointer. |
| `trash` | Move the pointer to the Drive trash. |
| `restore` | Bring the pointer back from the Drive trash. |
| `remove` | Permanently remove the pointer, not the document in Docs. |
| `sync` | Reconcile personal pointers with the complete list supplied by the service. Stack can remove duplicates and pointers not on that list. It does not repair shared drives. |

**`drive.sharing.describe`** asks the instance that owns a shared drive to report its current membership and roles. The owner replies with a `com.twake.drive.sharing.drive.state.v1` event. An instance that does not own the drive sends no reply. Silence does not mean the drive has no members.

**Proposed addition: `drive.pointer.describe`.** After a refusal or a missed event, the service can ask Stack about one pointer by instance, app, MIME type, external document ID and `fileId`. Stack checks the service's scope and the pointer's identity before returning its current `_rev`, drive (or personal space), parent folder and a version of the parent chain that changes when an ancestor moves. The service sends that version with `expectedRev` for a targeted move or removal. Only the requesting service receives the reply. A missing or unverifiable result never authorizes a write.

What if the lost event was the only way to learn the `fileId`? Before sending an `ensure` that can create a pointer, the service assigns that item a unique request ID and keeps it across retries and restarts. Stack chooses the file ID. Even after a crash, the service must be able to call `drive.pointer.describe` with the original request ID instead of the unknown `fileId` and recover the actual instance and `fileId` of the pointer Stack created or reused, including after redirection. The same scope and identity checks apply. Stack must never substitute another pointer to the same document.

### Message acknowledgements and delivery guarantees

Stack and `twake-docs-side-service` use two RabbitMQ mechanisms in both directions:

- **Publisher confirm:** RabbitMQ tells the sender it accepted the message. The recipient may not have processed it yet.
- **Consumer acknowledgement (ACK):** after processing the message, the recipient tells RabbitMQ it can stop delivering it. RabbitMQ does not forward this ACK to the sender.

For example, when Docs refuses a move, the service waits for RabbitMQ to confirm publication of the correction command before acknowledging the original move event. It does not wait for Stack to move the pointer back. Neither acknowledgement proves that the correction succeeded or that Docs accepted an operation. Neither is sufficient to clear `pending`.

RabbitMQ can retry delivery without the sender tracking each attempt. The lab has a separate dead-letter queue (DLQ) for each direction. An operator can replay messages from either queue independently:

- `twake-docs-side-service.dlq` holds events the service rejected without requeuing or could not process after retries.
- `stack.dead.letter.drive.pointers` holds commands Stack rejected without requeuing or that reached the queue's delivery limit.

A transient error on one item in `drive.pointer.batch` can cause RabbitMQ to redeliver the whole batch. In contrast, Stack logs and drops an item with a permanent error. Stack can then acknowledge the batch even though that item failed. The failed item does not go to the DLQ.

### Identity and writes

- Send a command without `expectedRev` and verify that Stack still applies the usual authorization and placement checks. Repeat with an outdated `expectedRev` on an otherwise valid write. Verify that Stack leaves the pointer unchanged and reports the refusal.
- On an English instance where `Report (copy)` is available, copy `Report` without supplying a name. Verify that Stack creates `Report (copy)` with the source MIME type and app instead of inferring a type from the generated name. Request `Report.txt` explicitly and verify that Stack rejects it without creating an entry.
- The candidate uses native files with four protected fields: the external document, the displayed role, the source read time, and the origin of a pending copy.
- Ordinary API writes must not set those fields. Stack must exclude pointers from both initial and incremental replication in legacy Cozy-to-Cozy sharing. This restriction does not apply to Docs synchronization or shared drives.
- Give the older source revision a later `asOf` than the newer revision. Deliver the two updates in both orders and verify that the newer revision wins each time.
- Keep Docs at title B, revision 7. Deliver A then B in separate batches, both at revision 7, and repeat in reverse order. Verify that Stack refuses the conflicting update and ends at B in both runs, correcting A but not rewriting B. Repeat with equal `asOf` values and no source revision. Change the pointer between the service's read and the correction and verify that Stack preserves the intervening edit. Replay an accepted command exactly and verify no second write.
- Check the actual root before saving a drive, regardless of how the request identifies it. Test `POST /sharings/drives` with `file_id` and with `folder_id`, `POST /sharings/drives/:id/:file-id/drives` and `POST /sharings/` with `drive: true`. For each path, verify that Stack rejects a pointer as the root, creates no drive and leaves the pointer unchanged. Repeat each case with an eligible ordinary file and verify that Stack creates the single-file drive.
- Move a personal pointer with a role into a shared drive. Have two members open the same pointer, one a reader in Docs and the other an editor. Verify that the shared entry contains neither a role nor a role version, that Drive shows neither member a Docs role and that only the editor can edit the document in Docs.
- Start with a personal pointer showing reader at revision 8. Before sharing, have the service send editor at 9 but delay the first delivery. Turn the existing folder into a shared drive without moving the pointer. Verify that the first shared read returns neither role nor role version. Make the same pointer personal again, then deliver editor at 9 before the service rereads Docs. The role must stay blank. A fresh read returns reader at 10. Verify that Stack applies it and keeps it on redelivery of the old command.
- Run that scenario separately for `ensure` and `sync` (`Wanted.Role`). Repeat both without comparable revisions, with clock skew making the pre-sharing read’s `asOf` later than the fresh read’s `asOf`. Keep both timestamps within five minutes of Stack’s clock and verify that both commands pass input validation. The role must still stay blank until the fresh read and remain reader afterwards.
- Start with a personal pointer with title B and role editor, both at revision 7 in Stack. Refuse title A at 7. Before the service rereads Docs, change the title to C and the role to reader at 8, then change only the title back to B at 9. Verify that the title correction records B at 9 but leaves editor at 7. Deliver the delayed update from 8. Stack must keep B at 9 and apply reader at 8. Repeat with increasing `asOf` times and no source revisions.
- Delay delivery of the revision 7 refusal until Stack accepts revision 8. Try to correct the revision 7 conflict using the current Stack `_rev` and a fresh title at revision 9. Verify that Stack refuses the obsolete correction without a write, even though neither `_rev` nor the source version is stale.
- Keep the title conflict and Stack `_rev` current. Have a second service replica send a different title as a correction with the matching `expectedRev`, an older `asOf` and no comparable source revision. Verify that Stack refuses the correction without changing the title, its stored `asOf` or `_rev`.
- A `sync` needs a complete personal list. Never send individual pages as complete lists. If the scan stops early or cannot fit in one `sync` (10,000 entries per list, 16 MiB per encoded batch), skip that `sync` and report the incomplete repair. Test 10,001 entries, an oversized body and an interrupted scan. No pointer may be deleted on the strength of a partial list.
- For shared writes, its `scope: drive` searches across owned drives. Require a drive-specific target, or an exact file ID for an existing pointer.

### Events and disclosure

- Use versioned CloudEvents for eligible file changes, and inspect what is actually published.
- Check that Stack maps the pointer MIME type to the intended app slug and that the app's manifest declares a matching opening route. Install a second app claiming the same type and verify that Drive never sends it the external ID, even when the designated app is unavailable. Check broker bindings and event workers separately.
- File events are off by default: they require a nonempty external ID and an allowed type.
- For commands with an unlisted type, the candidate only logs a warning.
- The file-type filter does not cover membership or link events. Review those, and owner replies to `drive.sharing.describe`, separately.
- Link events can identify ordinary files even without credentials, and file events include the full file metadata map.
- Attribution can name the instance owner rather than the writer. A link event, evidence of creation, or an unattributed write cannot by itself authorize Docs access.

### Recovery

- Stack can write an entry and fail before queuing the event.
- Event retries reuse an ID. Event timestamps are not sequence numbers.
- Both the entry and the last personal sync reject commands based on strictly older source reads, not equal ones. A hard delete removes the entry's time guard.
- Ordering within a group does not extend across batches or redirects.
- The failed-message queue and the member repair tool cannot reconstruct missing history.
- The candidate's timestamps and file IDs do not tie a correction to the exact move being undone. Personal repair does not repair shared entries or their Docs access.

### Tests before enabling an action that needs both systems

- Move a parent after Stack reads the pointer but before it commits a corrective `ensure`, a targeted `remove` or a `sync` removal. In all three cases verify that Stack preserves the new placement, reports the refusal and applies the next valid item in the batch.
- Have `ensure` create a pointer in Finance and lose its event. Keep another pointer to the same document in Direction. After a restart, recover the Finance pointer by request ID alone, check its current placement and permissions, then issue a targeted `remove`. Verify that only the Finance pointer disappears. Repeat with an `ensure` that reuses an existing pointer.
- Have an `ensure` intended for Finance fall back to Alice's personal instance because she cannot write to Finance. Lose the event, grant Alice write access to Finance and redeliver the same batch. Verify that `drive.pointer.describe` with the original request ID still returns the personal instance and the original `fileId`, and that no pointer was created in Finance.
- Stop Stack after it records a pending trash action. Before the next recovery scan, empty the trash manually. In a separate run, enable automatic cleanup for the instance context. Place the pointer and a regular file directly in the trash with both `updated_at` values older than the cutoff. Run cleanup and verify that it deletes the regular file before recovery starts. In both runs, verify that recovery finds the attempt and restores the pointer when Docs refuses the action.
- Repeat automatic cleanup with the pending pointer inside an expired trashed folder. Include a second expired folder containing only a regular file. Verify that cleanup removes the second folder and preserves the pending attempt and its restoration data. Verify that recovery restores the pointer after Docs refuses the action.
- Interrupt a folder move after the folder changes location but before Stack has recorded recovery details for every pointer. Verify that new viewers see no pointer titles, even for entries not yet marked `pending`. After restart, recovery must find every affected pointer. Repeat with a move that never committed in Stack and verify that the service requests no access change in Docs.
- Stop Stack after it records a provisional shared move but before it publishes the event. With an empty DLQ, verify that the stale attempt is found and the service checks Docs. Test acceptance, refusal and an unknown outcome.
- Deliver the same copy event to two service replicas before either receives a result. Lose one reply and replay the event. The attempt ID must identify one new document in Docs and one associated pointer. Confirmation clears `pending` only on that copy, not on a second copy of the same source.
- Let a member leave after a move event and an initial membership lookup. Deliver the first reply during a second lookup and withhold the second reply. Verify that neither the event nor the delayed reply grants or upgrades access, both during the move and during reconciliation.
- Move a pointer or its parent folder. While the move is pending, have a destination member with no prior access search via `POST /files/search`. Wait for a regular file added to the same destination folder after the move to appear. Once the move has been indexed, refresh all shards of the test index while the move is still pending. Only then check that the pointer is absent. For a direct move, pause indexing, have Docs refuse the move and let Stack reverse it. Once Stack clears the pending flag, verify that the same member cannot find the pointer even though the index still lists it in the destination. Resume indexing. For both direct and folder moves, refresh all shards after indexing the correction and verify that the title stays hidden. In a separate run, confirm the move and verify that the pointer appears once indexed.
- If Docs refuses a shared move, the correction refreshes both listings without overwriting a newer move or exposing the title at the rejected destination.
- Move a folder into a shared drive and have Docs refuse access changes for only some documents. Verify that only those pointers leave the rejected destination. Returning them to the same parent folder is not enough if that folder moved too.
- A confirmed folder deletion allows safe recreation only when current permissions and visibility permit it. An inaccessible folder or failed check does not trigger recreation.
- A connected Drive, and a Drive that misses the updates. In the latter case, reconnecting alone refreshes the affected listings, without a reload or a later file event.
- A reread denied because folder access was lost removes the cached rows.
