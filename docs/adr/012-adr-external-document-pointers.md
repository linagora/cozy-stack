# ADR: Project external documents into Drive through RabbitMQ

## Status

Proposed

## Date

2026-12-03

## Context

A person should be able to find and open an external document in Drive without storing the document in Cozy or giving its app a Stack administrator token. Docs is the first consumer. Its document hierarchy and access rules are not Drive folders and sharing rules. For example, revoking access in Docs must take effect even if a stale pointer still shows its title in Drive. Moving a pointer into a shared drive may express a request to change the audience; moving a file is not, by itself, authorization to grant access to the document.

This proposal takes [cozy-stack #5464](https://github.com/linagora/cozy-stack/pull/5464) at `5f3eadfc9aeddf1527b3b6205e41febc7fcfb092` as a starting point, not an accepted contract. Scope: pointer files, their lifecycle and placement, and the Stack signals needed to keep them in sync. Non-goals: a generic VFS change feed, rewriting organization-drive provisioning or its activity digest (ADRs 009 and 010), moving document content or ACLs into Cozy, porting the Docs/Drive UI or migration from the old Docs experiment, and guaranteeing cross-stack moves or copies.

## Decision

**Use a RabbitMQ command/event boundary and treat pointers as rebuildable projections. Start with a personal-only pilot, after explicit activation and trust controls are agreed and tested.** Shared-drive writes and audience-changing gestures are a separate step, not implied by accepting the personal contract.

- **State and authority.** The external app owns the document ID, content, hierarchy and effective access; it checks access whenever the document is opened. Stack owns file IDs, names and placement in its VFS and enforces Drive and sharing permissions. An instance owns its personal pointers; the shared-drive owner instance owns the drive pointer and membership, not its recipients. The side service computes desired pointers from authoritative state, not from event arrival order or a second ACL database. A pointer and its projected role never authorize document access. A copy remains a pending projection until the app creates a distinct document and the service adopts the copy.
- **Commands are privileged intent.** Keep the app-neutral `drive.pointer.batch` contract on `drive` / `stack.drive.pointers` (`ensure`, `remove`, `trash`, `restore`, personal `sync`, at most 200 items) and `drive.sharing.describe` for owner-side state. A batch has no application-level reply. The service uses no Stack admin API; the handler writes locally on its behalf. Keep the four pointer control fields (`externalId`, `externalRole`, `externalAsOf`, `externalCopyOf`) protected from ordinary API writes; replication may carry them onto replicas but must not overwrite an original's control fields. Personal reconciliation must leave drive pointers, received replicas and pending copies alone. Before allowing shared placement, agree on a drive-specific target or require an exact file ID for existing pointers: `scope: drive` at the pinned head searches across owned drives, not one drive. Check ready write membership on the owner before placing a pointer on a member's behalf. Distinguish an unavailable check from a denial; fallback must not broaden the audience.
- **Events are observations, not permissions or receipts.** Use versioned CloudEvents on `activity` for eligible pointer lifecycle, sharing-member changes, owner drive-state responses and share-link lifecycle. Keep the file feed restricted to nonempty external IDs with explicitly allowed pointer MIME types. A move can carry destination membership to avoid a describe round trip and a temporary withdrawal/regrant, but that list is a snapshot, not an access decision; missing fields or no describe response do not prove an empty or deleted drive. `actor` names the instance owner when available, not necessarily the writer; `by` and `author` describe the request when known; `written_by` is an attribution heuristic. Unattributed writes, link events and creation proof must not by themselves change document access. This matters for organization instances and cross-stack attribution.
- **Make the trust boundary explicit.** Give the integration a dedicated broker identity and limit publish and consume scope to the intended deployment. Require Stack-side enforcement of allowed app, MIME and instance scope before enabling a limited pilot on a shared deployment; `app` in the envelope is not authentication. Agree a minimal event schema and authorized consumers before enabling egress. In #5464, link events omit credentials but can refer to ordinary files, and file events include the entire VFS `metadata` map. Do not equate configuring `pointers.mimes` with restricting the whole feed or command privilege. Treat titles, member identities, event proofs and recovery payloads as sensitive; constrain tenant routing, retention and logging.

## Alternatives and consequences

- **Scoped HTTP API instead of broker commands.** An authenticated API could give per-request scoping and explicit per-item outcomes, at the cost of a new cross-instance API, credential lifecycle and coupling to Stack availability. Prefer the existing bus if we can constrain its equivalent privileges and observe outcomes. Do not hand out an admin token as a shortcut.
- **Describe on every move instead of including arrivals.** It sends less membership data with each file event, but adds a round trip and can temporarily remove access for a member of both drives. Keep the snapshot option for the shared phase only if authorized routing, size limits and freshness rules can be agreed.
- **Timestamp guards plus repair instead of a durable sequence, tombstones and an outbox.** The pinned head's post-write job can lose an event before enqueue. Job retries reuse an event ID; event timestamps are not sequence numbers. `asOf` is when the service read the source state. It and personal sync marks reject strictly older commands; equal times can still apply, and a hard delete leaves no per-pointer guard. A transient item error can replay a partially applied batch; permanent item errors are logged and dropped. Named-instance grouping preserves order inside a group, not across batches or redirects. Start with one worker, deduplicate deliveries, re-read authoritative state and reconcile personal drift within supported bounds. The inbound DLQ and member fixer are limited recovery tools, not replay of the missing event history. If losing a gesture or accepting a stale command is unacceptable for a shared workflow, require a stronger recovery/versioning design before enabling it.

## Activation and rollback

The head separates the manifest declaration, the Stack MIME allowlist, RabbitMQ enablement/bindings and event workers. The allowlist defaults closed for file events, but unlisted command MIME is only warned about; member/link messages are not MIME-gated. Require explicit enablement for both directions and known subjects before exposing the UI. Measure missed writes, retries, queue lag, reconciliation drift and stale titles separately from document access. On rollback stop new gestures/commands, suspend unsafe consumption without discarding backlogs, and keep Docs access checks and revocations working. Preserve documents and pointers for reviewed repair; re-enabling requires a fresh authoritative reconciliation, not a blind replay. Do not disable unrelated RabbitMQ integrations.

## Open questions

1. What is the approved broker/app/tenant boundary and field allowlist, particularly for member/link data and moves between organizations? When is stronger writer proof needed?
2. For shared drives, what identifies the target, what should a failed membership read or missing destination do, and who may authorize an audience change (including organization instances and Docs story S16)? What are the semantics of no describe response and an absent or stale membership snapshot?
3. What bounds and recovery objectives are acceptable for lag, stale titles, size and scans? Who owns alerts and repair of lost events and shared pointers, and what would require tombstones, versioned ordering or an outbox?

## Non-normative review sequence

| Slice | Depends on | Value and validation |
| --- | --- | --- |
| Pointer identity and protected metadata | Current master | Protect originals without changing ordinary files. Test API and replication boundaries, MIME and copy identity. |
| Personal batch writes and reconciliation | Pointer identity | Validate actual VFS state after stale, duplicate and partially applied batches; ensure replicas and drives are untouched. Keep consumption disabled by default. |
| Outbound events | Pointer identity; review in parallel with personal commands | Verify eligibility, payload minimization and retry behavior against observed publications; test unaffected ordinary traffic. Add membership, link and move/gesture coverage as a separate review before shared activation. |
| Shared targeting and drive-state contract | Personal commands and event schema | Verify owner/member/fallback rules, missing state and cross-organization handling, including supported move/copy cases. |
| Pilot wiring and operations | Personal commands and eligible file events; shared slice not needed | Check ACLs, failure recovery and rollback on pinned versions. Observe actual document access/revocation separately from pointer and title convergence. |

The [RabbitMQ contract](https://github.com/linagora/cozy-stack/blob/5f3eadfc9aeddf1527b3b6205e41febc7fcfb092/docs/rabbitmq.md#pointers) describes the candidate implementation. Results from the Docs–Drive prototype do not validate this upstream revision.
