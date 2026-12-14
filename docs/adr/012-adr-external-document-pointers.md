# ADR: Open a Docs document from Drive without copying it into Cozy

**Status:** Proposed

**Date:** 2026-12-03

## Summary

**Problem:** People write documents in Docs but look for their work in Drive. They should find those documents in Drive without remembering which ones live in Docs, without keeping two copies, and without giving Docs administrator access to Cozy Stack.

**Proposal:** Drive shows a native Drive file that refers to the document in Docs. We call this file a *pointer*. Opening it opens the document in Docs. Stack stores the pointer, not the document content. Docs keeps the document and decides who can read or edit it.

**Decision requested:** Should Cozy Stack adopt, for external apps, the approach of the Docs–Drive lab: one set of commands and events, with the rules below, for both personal and shared drives?

Accepting this ADR does **not** activate the integration.

**What the lab already does:** it uses RabbitMQ to send pointer commands to Stack and to report Drive changes back. It supports nominal personal and shared-drive workflows and can rebuild personal entries from current Docs state. It does not provide the recovery for incomplete operations described in Appendix A.

## Terms

- **Docs**: the external app. It stores the document and decides who can read or edit it.
- **Stack**: Cozy Stack. It stores the Drive entry and decides who can see it.
- **Pointer**: a Drive entry that refers to a Docs document by the ID Docs assigned to it.
- **Connector**: the service between Docs and Stack. It sends commands to Stack and receives Stack's events.
- **Provisional move**: a move shown in Drive while Docs has not yet confirmed the access change it requires.

## Who controls what

| | Stack | Docs |
| --- | :---: | :---: |
| Stores the entry identifier, display label and placement in Drive | ✓ | |
| Decides who can see the entry in Drive | ✓ | |
| Controls the document title and content | | ✓ |
| Place of the document in the Docs hierarchy | | ✓ |
| Rights on the document | | ✓ |

Consequences:

- A role shown in Drive is information, not a grant.
- Removing the pointer itself does not delete the document. Drive will not offer a separate action to permanently delete the document in Docs.
- Drive does not offer downloads or file version history for Docs pointers. The other applicable Drive actions must work, including creating, copying, renaming, moving, trashing and restoring. A copy stays pending until Docs creates a distinct document and the connector associates it with the copied entry.
- Ordinary Drive files do not change: they are still stored, opened and shared as before, without Docs.

In the lab, when the document owner trashes a pointer from Drive, the document moves to the Docs trash. Restoring it brings back the same document. The lab's documented rule for emptying the Drive trash is to remove only the pointer, not the document in the Docs trash.

## In a personal drive

Alice can read *Team budget* in Docs. In the pilot, she finds an entry named *Team budget* in her personal Drive. Opening it takes her to the document in Docs, not to a file download from Stack.

If Alice creates a document from a Drive folder, its pointer goes in that folder. If no Drive folder is specified, Stack must place the new personal pointer in the Docs [magic folder](../files.md#magic-folders), `/Docs` by default. Stack finds or creates this folder on demand. Only the pointer goes there, not the document itself.

The lab currently uses a configurable folder name instead. The magic folder is part of this proposal.

Docs checks Alice's current rights on every open. If her access was revoked a minute ago, Docs refuses to open the document, even if Drive still lists the title.

**Seeing the title does not grant access.** Like other native files, a pointer and its title are visible to people who can see that entry under normal Drive permissions, including existing Drive sharing. The proposal accepts that they may see the title even if Docs denies them access to the document.

## In a shared drive

Bob moves the *Team budget* entry into the Finance shared drive.

- **Stack checks the move.** Bob must be allowed to remove the entry from its source and to add it to the exact destination, with the owners of those locations where applicable. The instance that owns a shared drive owns its entries and its membership, not the instances of its members.
- **Moving the entry grants nothing by itself.** Carol, a Finance member, does not get access to the document just because Bob moved the entry there. Only Docs can grant that access. Likewise, a move or a removal does not on its own revoke access or delete a document.

Use the lab's rules as the starting point for access changes requested from Drive. For example, Docs can grant access based on a shared drive's accepted members and their reader or editor roles. If that grant goes away, a member may still have access through a separate Docs grant.

When the move also asks Docs to change who can open the document:

- Drive may show Bob a provisional move, not a completed one.
- The entry and its title must not be revealed to anyone not already allowed to see them.
- If Docs refuses, Stack must correct the stored placement without undoing a newer change. Drive must show the corrected listings, including after a reconnect.

[Appendix A](#appendix-a-recovering-from-incomplete-operations) covers recovery when the original folder is gone or the result is unknown.

## How the first rollout works

The first rollout covers Docs pointers in both personal and shared drives. Shared-drive changes are in scope, but each action must meet the conditions for enabling it below.

**Messages.** The connector reads the current document state in Docs and asks Stack, by message, to create, update or remove entries. In the other direction, Stack reports eligible changes. A report is an observation: it does not prove that a command succeeded and it does not allow anyone to change rights.

**Repairing personal entries.**

- To rebuild personal entries, the connector tells Stack which entries should exist according to current Docs permissions. It does not rely on a second permissions list or on the order of messages.
- Personal repair leaves alone shared-drive entries, replicas received from others and copies awaiting a new document. It does not repair shared-drive changes.

**Why use RabbitMQ for Stack?** The lab uses RabbitMQ for commands to Stack and events from Stack. The connector uses HTTP separately to read the current state from Docs.

A scoped HTTP API on Stack would let us authenticate each request and return a result for each item. It would also require a new cross-instance API, credentials, and a reachable Stack for each request. The proposal keeps RabbitMQ for Stack, provided we can limit the connector's privileges and verify what actually changed.

**Unreliable delivery.** Messages can arrive twice, out of order, or not at all. For the pilot: run one worker, ignore duplicate deliveries, and reread the current state to repair personal entries. This favors a listing that can be corrected over an ordered history of every action. It never justifies delaying a revocation in Docs.

## Conditions for enabling it

1. **Restricted connector.** Give the connector its own broker credentials, and limit what it can send and receive to the intended deployment. On a shared deployment, Stack enforces which apps, pointer file types and instances the connector may act on. An app name in a message does not authenticate its sender.
2. **Restricted events.** Agree who may receive events and which fields they need. Restrict routing, retention and logging of titles, member identities, evidence of who acted, and recovery data.
3. **Explicit activation and measurement.** Enable commands and events explicitly for known participants before exposing the UI. Measure missed writes, retries, queue delay, differences found during repair, and stale titles. Test actual access and revocation in Docs separately.
4. **No early success.** For any action that needs both systems, a local change is not final: Drive does not report success until both systems confirm their part. Verify recovery from an interruption before enabling the action; the current implementation does not guarantee it.
5. **Access changes from Drive.** Before enabling an action, verify who may request the change and who may authorize it in Docs under the lab's rules, including across organizations if applicable. Stack must verify who made the change, not just that someone could write to the folder. Set the size and age of membership list the workflow accepts.

## Open questions

- What should Drive show when an action that needs Docs cannot finish?
- The lab identifies the writer on supported member requests and uses timestamped membership lists. Which write paths can we rely on to identify the writer, and what size and age limits should apply to membership lists?
- What delays and scan sizes are acceptable, and who assists when recovery cannot finish automatically?

## Out of scope

This proposal does not:

- guarantee moves or copies between Stacks;
- introduce a feed of all file changes;
- change organization-drive provisioning or activity digests;
- port the earlier Docs/Drive interface or migrate its data.

## Appendix A: Recovering from incomplete operations

### Pending operations

A change that only affects Drive can finish in Stack. A change that also needs Docs cannot be made atomic: Stack and Docs do not commit together. Checking permissions first avoids obvious failures but guarantees nothing, because permissions and folders can change before either write. For a provisional write, Stack needs a way to recover after a restart, even if the notification was never sent.

When Stack writes a provisional change to a pointer, it adds a `pending` field to the file’s metadata. Stack removes that field when Docs confirms the operation. If Docs refuses, Stack corrects the provisional change as described below. How Drive displays a file with `pending` metadata is still open.

### Rollback of a provisional move

| Situation | What recovery must do |
| --- | --- |
| Docs confirms the refusal | Correct only the Stack state that still belongs to the rejected attempt. Each system must check that the action is still current when it applies a delayed write or correction, not just beforehand. If someone has since changed the entry or its access, reconcile from the current state, not from an old snapshot. Never restore a revoked Docs right or remove an unrelated grant. |
| Timeout, missing reply or crash | No automatic rollback: Docs may already have applied the change. Keep the `pending` field until a reply or a check with Docs establishes the outcome of that specific attempt. Never retry an uncertain create or copy as a new action. |
| Original folder after a refusal | If the attempt is still current, remove the rejected placement. Return the entry to its original folder if the write is still permitted there and does not widen visibility. If deletion is confirmed, Stack may recreate an equivalent folder under the original parent, but only if current permissions allow both creating the folder and returning the entry without widening visibility. |
| Original folder cannot be used or safely recreated | An inaccessible folder or a failed check does not prove deletion. Do not recreate the folder in either case. If the rejected attempt is still current, keep its entry out of unapproved listings, retain enough information for assisted repair, and report the failure to an authorized user. |
| Folder or batch only partly succeeds | Report partial results and repair the affected entries. One result does not cover every item. |

A correction changes stored state, not just what the initiating user sees:

- When connected, Drive must refresh both affected listings through real-time updates.
- On reconnect or reload, Drive must reread the current permitted listings and any outstanding result from Stack, even if every update was missed.
- Once Drive learns that access to a folder is gone, it must stop showing the folder's cached contents.

### Verifying shared-drive membership

Two options:

- **Members in the move event.** Saves a lookup and helps avoid removing then restoring access for someone who is in both drives.
- **Ask the owner each time.** Discloses fewer identities in events.

In both cases, a missing field or a missing reply does not mean the drive is empty or deleted.

## Appendix B: Implementation reference and checks

[#5464](https://github.com/linagora/cozy-stack/pull/5464) is a candidate implementation, not an approval of the design. Its [message contract at the reviewed revision](https://github.com/linagora/cozy-stack/blob/5f3eadfc9aeddf1527b3b6205e41febc7fcfb092/docs/rabbitmq.md#pointers) describes the wire format. The earlier Docs–Drive prototype does not validate that revision: check the exact versions proposed for each rollout. The first rollout needs commands and events for eligible entries in both kinds of drive. Shared writes must identify the exact target. Review membership and link events separately; enable them only if an action needs them and they meet the disclosure rules above.

### Identity and writes

- The candidate uses native files with four protected fields: the external document, the displayed role, the source read time, and the origin of a pending copy.
- Ordinary API writes must not set those fields. Replication may carry them to replicas but must not overwrite an original's fields.
- The app-neutral `drive.pointer.batch` command supports `ensure`, `remove`, `trash`, `restore` and personal `sync`, up to 200 items, without a per-batch reply. Inspect the resulting entries after stale, duplicate and partially applied batches.
- For shared writes, its `scope: drive` searches across owned drives. Require a drive-specific target, or an exact file ID for an existing pointer.

### Events and disclosure

- Use versioned CloudEvents for eligible file changes, and inspect what is actually published.
- Check separately the app's manifest declaration, Stack's list of allowed file types (MIME types), broker bindings and event workers.
- File events are off by default: they require a nonempty external ID and an allowed type.
- For commands with an unlisted type, the candidate only logs a warning.
- The file-type filter does not cover membership or link events. Review those, and owner replies to `drive.sharing.describe`, separately.
- Link events can identify ordinary files even without credentials, and file events include the full file metadata map.
- Attribution can name the instance owner rather than the writer. A link event, evidence of creation, or an unattributed write cannot by itself authorize Docs access.

### Recovery

- Stack can write an entry and fail before queuing the event.
- Event retries reuse an ID. Event timestamps are not sequence numbers.
- On the command side, a transient item error can replay a partly applied batch; permanent item errors are logged and dropped.
- Both the entry and the last personal sync reject commands based on strictly older source reads, not equal ones. A hard delete removes the entry's time guard.
- Ordering within a group does not extend across batches or redirects.
- The failed-message queue and the member repair tool cannot reconstruct missing history.
- The candidate's timestamps and file IDs do not tie a correction to the exact move being undone. Personal repair does not repair shared entries or their Docs access.

### Tests before enabling an action that needs both systems

- Stack writes, then crashes before sending the event.
- Docs applies the change, then its reply is lost.
- While a shared move is pending, a destination member not already allowed to see the entry cannot see it or its title.
- If Docs refuses a shared move, the correction refreshes both listings without overwriting a newer move or exposing the title at the rejected destination.
- A confirmed folder deletion allows safe recreation only when current permissions and visibility permit it. An inaccessible folder or failed check does not trigger recreation.
- A connected Drive, and a Drive that misses the updates. In the latter case, reconnecting alone refreshes the affected listings, without a reload or a later file event.
- A reread denied because folder access was lost removes the cached rows.
