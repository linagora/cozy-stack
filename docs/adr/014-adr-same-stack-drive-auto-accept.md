# ADR 014: Batch same-stack drive auto-accepts on the owner

## Status

Proposed

## Date

2026-12-04

## Context

Adding a group to a drive starts one invitation goroutine per unsent member.
Each recipient that trusts the sender queues its own auto-accept job. The job
posts an answer to the owner, even when the same stack serves both instances.
These answers can all read the same owner sharing revision. Each successful
`ProcessAnswer` also starts `Setup`. For drives, setup takes the sharing lock
and sends the member list to the other recipients. One group addition can
therefore produce competing owner writes and many copies of nearly the same
list. [Invitation dispatch](../../model/sharing/invitation.go) ·
[Auto-accept worker](../../model/sharing/autoaccept_job.go) ·
[Answer exchange](../../model/sharing/oauth.go) · [Setup](../../model/sharing/setup.go)

## Decision

The owner processes the eligible local members of a bulk drive invitation in
one batch. A stack process takes one member at a time through the invitation
and answer exchange by calling the sharing model on both instances. External
invitations share a per-sharing concurrency limit. Local work can continue
while an external peer is slow or waiting for a user to answer.

| Recipient | Invitation and acceptance |
| --- | --- |
| Same stack, trusted sender, non-interactive drive invitation | Complete the exchange locally under the recipient's auto-accept policy. |
| Same stack, manual acceptance required | Deliver the ordinary invitation. The recipient chooses when to accept. |
| External instance | Send the existing HTTP invitation within the concurrency limit. The remote instance decides how and when to answer. |

Use the stack's instance registry to resolve a local recipient. Evaluate
`IsTrustedMember` on that recipient against the actual owner. Under the
recipient's acceptance lock, reload the invitation and recheck the sender,
sharing ID, invitation state and trust before issuing credentials. This also
coordinates a batch with a user who opens the invitation at the same time.
[Local instance lookup](../../model/sharing/sharing.go) · [Trust policy](../../model/sharing/trust.go)

### Refactor the answer exchange

1. Share the existing construction of each recipient's invitation between
   the local call and the HTTP sender. It includes that member's drive token
   and invitation state, and exposes instance URLs only for the owner and
   that recipient. Create the recipient request and its usual drive shortcut.
2. Separate preparing the recipient's answer, applying it on the owner, and
   saving the returned credentials on the recipient. The HTTP handler and the
   local batch use the same owner operation. Preserve invitation validation,
   OAuth scopes, and proof that a repeated answer came from the invited
   instance. The local path can verify that proof against the resolved
   recipient's OAuth implementation.
3. Give one worker ownership of the local batch per owner instance and
   sharing ID across stack processes. Other sharings can progress in parallel.
   Apply each answer against the current owner revision. On a conflict, reload
   and recheck that member's invitation. Preserve a manual or external answer
   that already completed and skip a member whose invitation was revoked or
   replaced. Run the batch after the inviting caller releases its sharing lock.
4. Separate the drive roster notification from the per-member owner operation.
   After the batch commits its changes, reload the roster and publish one
   round to eligible recipients, outside the owner mutation lock. For a local
   recipient, verify the owner and enforce the recipient endpoint's credential
   checks before applying the filtered roster through `UpdateRecipients`.
   External recipients receive the existing roster request. Manual and
   federated acceptances continue to trigger their usual notification.

### Recovery

Record pending batch work with the owner write that adds the invitations. A
worker must be able to rediscover it after restart. A queue message can wake the
worker early. The batch tracks the sharing and invitations by identity and
reads credentials from the appropriate instance.

An owner write and a recipient write can succeed separately. If the owner
saves an answer and the process stops before the recipient saves its
credentials, the owner already sees that member as ready. On retry, check the
recipient too. If the same invitation is still valid, finish the authenticated
exchange using the existing lost-response rules. Skip completed pairs and
reuse their shortcuts. A revocation or replacement takes precedence over a
retry. Record a transient failure for that member and continue with the
others. Keep roster publication pending until the round completes or failed
deliveries are recorded for retry. Acknowledging a round must preserve changes
that arrived while it was running.

## Alternatives and tradeoffs

- **Pace all invitations over HTTP.** This is a smaller change and is useful
  for external instances. Delivery only queues the remote auto-accept job, so
  even serial sends can result in simultaneous answers later.
- **Batch roster notifications.** This reduces repeated sends after acceptance.
  The owner can still hit a CouchDB conflict before it schedules a notification.
  The local batch can use the proposed scheduler when available. [PR #5145](https://github.com/linagora/cozy-stack/pull/5145)
- **Store members separately.** This also addresses contention from manual and
  federated answers, at the cost of a storage migration. The local batch can
  be evaluated independently with the current sharing documents. [PR #5146](https://github.com/linagora/cozy-stack/pull/5146)

## Verification

- Attach a group of 100 trusted local members. Verify every recipient can read
  the drive with its assigned rights and sees the final member statuses. Count
  local invitation and answer HTTP calls (expected zero) and roster rounds
  (one for an uninterrupted batch). Compare completion time and owner write
  conflicts with the current [org-drive fanout scenario](../../tests/load/ORG-DRIVE-FANOUT.md).
- Mix local auto-accept, local manual and external recipients. Verify the
  manual invitation stays pending, the external peer completes the existing
  HTTP exchange, and local members finish while that peer is slow.
- Run two stack workers for the same sharing. Interrupt the batch after the
  owner commits and before the recipient saves. Retry with one invitation
  still valid and another revoked. Verify usable credentials and one shortcut
  for the accepted member, no access for the revoked member, and the final
  roster on the remaining recipients.
