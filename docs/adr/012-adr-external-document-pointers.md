# ADR: Open a Docs document from Drive without copying it into Cozy

**Status:** Proposed

**Date:** 2026-12-03

A person looking for their work in Drive should not have to remember which documents they wrote in Docs. They should be able to find those documents in Drive without keeping two copies or giving Docs administrator access to Cozy Stack.

**Proposal:** Show an entry in Drive that refers to the document in Docs. We call this entry a *pointer*. Stack manages the entry; Docs keeps the document and decides who can read or edit it.

**Decision requested:** Should Stack use its existing message broker, RabbitMQ, to maintain entries it can rebuild from the external app’s records? We propose one set of commands and events for external apps, with Docs in personal Drives as the first pilot. A yes would not turn the pilot on, settle how Stack stores a pointer, or authorize writes to shared drives.

## What the user opens

Suppose Alice can read *Team budget* in Docs. In the proposed pilot she can find an entry named *Team budget* in her personal Drive. Opening that entry takes her to the document in Docs, not to a file download from Stack. Docs checks Alice’s current rights on every open. If her access was revoked a minute ago, Docs refuses to open it even if Drive still lists the title.

Stack keeps what Drive needs for the entry: its own identifier, the displayed name and placement, and a reference to the document ID assigned by Docs. Stack controls access to the Drive entry. Docs alone controls the content, the document’s place in the Docs hierarchy and the rights on the document itself. A role shown in Drive is information, not a grant. Removing an obsolete entry does not delete the document.

Ordinary Drive files are still stored, opened and shared as before; they do not go through Docs.

The title itself can reveal information even when Docs refuses access. Before enabling the pilot, maintainers must settle who may see the entry and its title, including through existing Drive sharing. Whether the entry should be a native Drive file or a separate private record displayed in Drive is open.

## How the personal pilot would work

A service connecting Docs and Stack would read the current document state in Docs and ask Stack, by message, to create, update or remove personal entries. Stack would make the local changes on behalf of that service. In the other direction, Stack would report eligible changes. A report is an observation, not proof that a command succeeded or permission to change anyone’s rights.

Entries must be rebuildable: the service tells Stack which personal entries should exist, and Stack corrects differences. The service uses current Docs permissions, not a second permissions list or the order messages arrive in. Personal repair must leave shared-drive entries, replicas received from others and copies awaiting a new document alone.

Two trade-offs matter for the pilot:

- A scoped HTTP API could authenticate each request and return a result for each item. It would also require a new cross-instance API, credentials and a reachable Stack for each request. Prefer RabbitMQ only if we can limit the service’s privileges and verify what actually changed.
- Messages can arrive twice, out of order or not at all. Start with one worker, ignore duplicate deliveries and reread current state to repair personal entries. This favors a listing that can be corrected over an ordered history of every action. It is not a reason to delay a Docs revocation.

## Conditions for turning it on or off

- Give the service its own broker credentials and limit what it can send and receive to the intended deployment. On a shared deployment Stack must enforce which apps, pointer file types and instances it may act on. An app name in a message does not authenticate its sender. Agree who may receive events and which fields they need; restrict routing, retention and logging of titles, member identities, evidence about who acted, and recovery data.
- Enable commands and events explicitly for known participants before exposing the UI. Measure missed writes, retries, queue delay, differences found during repair and stale titles. Test actual access and revocation in Docs separately. Acceptable delays, scan sizes and who responds to a failed repair remain open.
- To roll back, stop new pointer actions and commands. Pause unsafe message processing without discarding queued work or disabling unrelated integrations. Preserve documents and entries, keep Docs access checks running, and rebuild from current state before resuming rather than blindly replaying old commands.

## What is deferred

Moving *Team budget* into a shared drive could mean “ask Docs to share this document with these people.” The move itself cannot grant access. In a shared phase, the instance that owns the drive, not a recipient, would own its pointer and membership. Stack would have to identify the exact destination and confirm with the owner that the member has active write access there. A failed membership lookup is not a denial or evidence of an empty drive; a fallback must not expose the entry to more people.

Including destination members in a move event would save a lookup and avoid temporarily removing and restoring access for someone in both drives. Asking the owner for the list each time would disclose fewer identities in events. Missing fields or no reply do not mean the drive is empty or deleted. Before enabling shared moves, decide who may authorize an audience change (especially across organizations), how to verify the writer, and how large and how old a membership list may be.

Copying a pointer is not copying a document: the copy stays pending until Docs creates a distinct document and the service associates it with that copy.

This proposal does not guarantee moves or copies between Stacks, introduce a feed of all file changes, change organization-drive provisioning or activity digests, or port the earlier Docs/Drive interface or migrate its data.

## Implementation reference, not approval

[#5464](https://github.com/linagora/cozy-stack/pull/5464) is a candidate implementation. Its [message contract at the reviewed revision](https://github.com/linagora/cozy-stack/blob/5f3eadfc9aeddf1527b3b6205e41febc7fcfb092/docs/rabbitmq.md#pointers) describes the wire format. The earlier Docs–Drive prototype is not validation of that revision. The personal pilot needs personal commands and events about eligible entries, not shared targeting, membership or link events. On the exact versions proposed for the pilot, check the following:

### Identity and writes

The candidate uses native files. Its four protected fields identify the external document, displayed role, source read time and origin of a pending copy. Ordinary API writes must not set those fields; replication may carry them to replicas but must not overwrite an original’s fields.

The app-neutral `drive.pointer.batch` supports `ensure`, `remove`, `trash`, `restore` and personal `sync`, up to 200 items, without a per-batch reply. Inspect the resulting entries after stale, duplicate and partially applied batches. For shared writes, its `scope: drive` searches across owned drives; require a drive-specific target or an exact file ID for an existing pointer.

### Events and disclosure

Use versioned CloudEvents for eligible file changes and inspect what is actually published. Check the app’s manifest declaration, Stack’s list of allowed file types (MIME types), broker bindings and event workers separately.

File events default to off: they require a nonempty external ID and an allowed type. The candidate only warns for commands with an unlisted type; the file-type filter does not cover membership or link events. Review those and owner replies to `drive.sharing.describe` separately. Link events can identify ordinary files even without credentials, and file events include the full file metadata map. Attribution can name the instance owner rather than the writer. A link event, evidence of creation or an unattributed write cannot by itself authorize Docs access.

### Recovery

Stack can write an entry and fail before queuing the event. Event retries reuse an ID; event timestamps are not sequence numbers. On the command side, a transient item error can replay a partly applied batch; permanent item errors are logged and dropped. Both the entry and the last personal sync reject commands based on strictly older source reads, not equal ones. A hard delete removes the entry’s time guard. Ordering within a group does not extend across batches or redirects.

The failed-message queue and member repair tool cannot reconstruct missing history. If a shared workflow cannot tolerate a lost action or stale command, require stronger ordering, persistent deletion records or reliable publication tied to the write before enabling it.
