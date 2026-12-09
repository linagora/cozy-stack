# ADR: Open a Docs document from Drive without copying it into Cozy

**Status:** Proposed

**Date:** 2026-12-03

A person looking for their work in Drive should not have to remember which documents they wrote in Docs. They should be able to find those documents in Drive without keeping two copies or giving Docs administrator access to Cozy Stack.

**Proposal:** Show an entry in a personal or shared drive that refers to the document in Docs. We call this entry a *pointer*. Stack manages the entry; Docs keeps the document and decides who can read or edit it.

**What the lab already does:** The Docs–Drive lab uses RabbitMQ to send pointer commands to Stack and report Drive changes back. It can rebuild personal entries from current Docs state.

**Decision requested:** Should Cozy Stack adopt that approach for external apps, with one set of commands and events and the rules below for both personal and shared drives? The lab is a starting point, not proof that the Stack implementation proposed for adoption meets these rules. Docs in personal Drives would be the first rollout. Accepting the design would not activate the integration, choose how Stack stores a pointer, or decide who may request a Docs access change from Drive.

## What the user opens

Suppose Alice can read *Team budget* in Docs. In the proposed pilot she can find an entry named *Team budget* in her personal Drive. Opening that entry takes her to the document in Docs, not to a file download from Stack. Docs checks Alice’s current rights on every open. If her access was revoked a minute ago, Docs refuses to open it even if Drive still lists the title.

Stack keeps what Drive needs for the entry: its own identifier, the displayed name and placement, and a reference to the document ID assigned by Docs. Stack controls access to the Drive entry. Docs alone controls the content, the document’s place in the Docs hierarchy and the rights on the document itself. A role shown in Drive is information, not a grant. Removing an obsolete entry does not delete the document.

Ordinary Drive files are still stored, opened and shared as before; they do not go through Docs.

The title itself can reveal information even when Docs refuses access. Before enabling pointers in either kind of drive, maintainers must settle who may see the entry and its title, including through existing Drive sharing. Whether the entry should be a native Drive file or a separate private record displayed in Drive is open.

## What changes in a shared drive

Suppose Bob moves the *Team budget* entry into the Finance shared drive. Stack must check that Bob can remove it from its source and add it to the exact destination, with the owners of those locations where applicable. The instance that owns a shared drive owns its entries and membership, not the instances of its members. Carol, a Finance member, does not get access to the document just because Bob moved the entry there. Docs alone can grant that access.

If a move also asks Docs to change who can open the document, Drive may show Bob a provisional move, not a completed one. It must not reveal the entry or its title to anyone not already allowed to see it. If Docs refuses, Stack must correct the stored placement without undoing a newer change. Drive must show the corrected listings, including after reconnect. [Appendix A](#appendix-a-recovering-from-incomplete-operations) covers how to recover if the original folder is gone or the result is unknown.

Who may request a Docs access change by moving or removing an entry, and who may approve it in Docs, remain open, especially across organizations. A move or removal does not on its own grant or revoke access or delete a document. Whether Drive should offer a separate action to delete the document in Docs also remains open.

## How the first rollout would work

A service connecting Docs and Stack would read the current document state in Docs and ask Stack, by message, to create, update or remove entries. In the other direction, Stack would report eligible changes. A report is an observation, not proof that a command succeeded or permission to change anyone’s rights.

The first rollout covers personal entries only. To rebuild them, the service tells Stack which entries should exist according to current Docs permissions, rather than a second permissions list or the order of messages. Personal repair must leave shared-drive entries, replicas received from others and copies awaiting a new document alone. The pilot’s write paths must reject shared-drive pointer changes, not just hide the actions in Drive.

A scoped HTTP API could authenticate each request and return a result for each item. It would also require a new cross-instance API, credentials and a reachable Stack for each request. Prefer RabbitMQ only if we can limit the service’s privileges and verify what actually changed. Messages can arrive twice, out of order or not at all. For the pilot, start with one worker, ignore duplicate deliveries and reread current state to repair personal entries. This favors a listing that can be corrected over an ordered history of every action. It is not a reason to delay a Docs revocation.

## Conditions for enabling it

- Give the service its own broker credentials and limit what it can send and receive to the intended deployment. On a shared deployment Stack must enforce which apps, pointer file types and instances it may act on. An app name in a message does not authenticate its sender. Agree who may receive events and which fields they need; restrict routing, retention and logging of titles, member identities, evidence about who acted, and recovery data.
- Enable commands and events explicitly for known participants before exposing the UI. Measure missed writes, retries, queue delay, differences found during repair and stale titles. Test actual access and revocation in Docs separately. Acceptable delays, scan sizes and who responds to a failed repair remain open.
- For any action that needs both systems, a local change is not final. Drive must not report success until both systems’ parts are confirmed. Verify recovery from an interruption before enabling the action; this is not a guarantee of the current implementation.
- Before enabling moves that request Docs access changes, agree who may request one and who may approve it in Docs, how Stack verifies the writer, and what size and age of membership list the workflow can accept.

## Other open actions and limits

Copying a pointer is not copying a document: the copy stays pending until Docs creates a distinct document and the service associates it with that copy. The allowed create, copy, rename, trash and restore actions that affect Docs, and what users see when they cannot finish, need separate agreement before they are enabled.

This proposal does not guarantee moves or copies between Stacks, introduce a feed of all file changes, change organization-drive provisioning or activity digests, or port the earlier Docs/Drive interface or migrate its data.

## Appendix A: Recovering from incomplete operations

### Rollback of a provisional move

A change that only affects Drive can finish in Stack. When it also needs Docs, checking permissions first can avoid obvious failures but does not guarantee the result: permissions and folders can change before either write. Stack and Docs do not commit together. For a provisional write, Stack needs a way to recover after a restart even if the notification was never sent.

| Situation | What recovery must do |
| --- | --- |
| Docs confirms refusal | Correct only Stack state that still belongs to the rejected attempt. Each system must check that the action is still current when applying a delayed write or correction, not just beforehand. If someone has since changed the entry or its access, reconcile from current state, not an old snapshot. Do not restore a revoked Docs right or remove an unrelated grant. |
| Timeout, missing reply or crash | No automatic rollback: Docs may already have applied the change. Keep the attempt pending or unresolved unless a reply or a check with the responsible system establishes the outcome of that specific attempt. Do not retry an uncertain create or copy as a new action. |
| Original folder unavailable after a refusal | If the attempt is still current, remove the rejected placement. Return the entry to its original location only if that location still exists and permits the write and visibility. Do not recreate the original folder or leave the entry exposed at the rejected destination. A recovery location must be explicitly permitted without widening visibility; otherwise keep the entry out of unapproved listings and retain enough information to resolve and report the failure to an authorized user. An unavailable check does not prove that the folder is gone. The location or assisted repair process remains open. |
| Folder or batch changes only partly succeed | Report partial results and repair the affected entries. Do not assume one result covers every item. |

A correction changes stored state, not just what the initiating user sees. Drive’s real-time updates should refresh both affected listings when connected. On reconnect or reload, Drive must reread the current permitted listings and any outstanding result from Stack even if every update was missed. Once Drive learns that folder access is gone, it must stop showing its cached contents.

### Verifying shared-drive membership

Including destination members in a move event would save a lookup and can help avoid temporarily removing and restoring access for someone in both drives. Asking the owner for the list each time would disclose fewer identities in events. Missing fields or no reply do not mean the drive is empty or deleted. How to verify the writer and how large or old a membership list may be remain open.

### Rolling back a deployment

This is different from correcting one refused operation. Stop new pointer actions and commands, and pause unsafe message processing without discarding queued work or disabling unrelated integrations. Preserve documents and entries, keep Docs access checks running, and rebuild from current state before resuming rather than blindly replaying old commands.

## Appendix B: Implementation reference and checks

[#5464](https://github.com/linagora/cozy-stack/pull/5464) is a candidate implementation, not approval of the design. Its [message contract at the reviewed revision](https://github.com/linagora/cozy-stack/blob/5f3eadfc9aeddf1527b3b6205e41febc7fcfb092/docs/rabbitmq.md#pointers) describes the wire format. The earlier Docs–Drive prototype is not validation of that revision. Check the exact versions proposed for each rollout. The personal pilot needs personal commands and events about eligible entries, not shared targeting, membership or link events.

### Identity and writes

The candidate uses native files. Its four protected fields identify the external document, displayed role, source read time and origin of a pending copy. Ordinary API writes must not set those fields; replication may carry them to replicas but must not overwrite an original’s fields.

The app-neutral `drive.pointer.batch` supports `ensure`, `remove`, `trash`, `restore` and personal `sync`, up to 200 items, without a per-batch reply. Inspect the resulting entries after stale, duplicate and partially applied batches. For shared writes, its `scope: drive` searches across owned drives; require a drive-specific target or an exact file ID for an existing pointer.

### Events and disclosure

Use versioned CloudEvents for eligible file changes and inspect what is actually published. Check the app’s manifest declaration, Stack’s list of allowed file types (MIME types), broker bindings and event workers separately.

File events default to off: they require a nonempty external ID and an allowed type. The candidate only warns for commands with an unlisted type; the file-type filter does not cover membership or link events. Review those and owner replies to `drive.sharing.describe` separately. Link events can identify ordinary files even without credentials, and file events include the full file metadata map. Attribution can name the instance owner rather than the writer. A link event, evidence of creation or an unattributed write cannot by itself authorize Docs access.

### Recovery

Stack can write an entry and fail before queuing the event. Event retries reuse an ID; event timestamps are not sequence numbers. On the command side, a transient item error can replay a partly applied batch; permanent item errors are logged and dropped. Both the entry and the last personal sync reject commands based on strictly older source reads, not equal ones. A hard delete removes the entry’s time guard. Ordering within a group does not extend across batches or redirects.

The failed-message queue and member repair tool cannot reconstruct missing history. The candidate’s timestamps and file IDs do not tie a correction to the exact move being undone, and personal repair does not repair shared entries or their Docs access.

Before enabling an action that needs both systems, verify recovery after Stack writes but crashes before sending the event, and after Docs applies the change but its reply is lost. For shared moves, verify that a refusal corrects both listings without overwriting a newer move or exposing the title when the original folder is unavailable. Test a connected Drive and a Drive that misses the updates: in the latter case, reconnect alone must refresh the affected listings, without a reload or a later file event. Verify that a reread denied because folder access was lost removes the cached rows.
