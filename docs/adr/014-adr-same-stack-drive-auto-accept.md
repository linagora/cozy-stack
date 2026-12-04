# ADR: Batch same-stack drive auto-accepts on the owner

## Status

Proposed

## Date

2026-12-04

## Context

When a group is added to a drive, all its members are invited at once, and every member who trusts the owner answers at once:

1. The owner starts one goroutine per new member, with no limit ([invitation](../../model/sharing/invitation.go)).
2. Each member who trusts the owner queues an auto-accept job ([auto-accept job](../../model/sharing/autoaccept_job.go)).
3. The job sends the answer to the owner over HTTP, even when both instances run on the same stack ([answer](../../model/sharing/oauth.go)).
4. The owner saves each answer in the sharing document. The answers can all start from the same revision, and `ProcessAnswer` retries a conflict only once.
5. Each saved answer starts `Setup`, which takes the sharing lock and sends the member list to all the other members ([setup](../../model/sharing/setup.go)).

For a group of 100 members, that is 100 answers competing for one document, and up to 100 rounds of almost the same member list, each sent to all the other members.

## Decision

The owner accepts the trusted members of its own stack in one batch, one member at a time, without HTTP. Other members keep the HTTP invitation, with a limit on parallel requests per sharing, so a slow instance does not hold back the batch.

| Member | What happens |
| --- | --- |
| Same stack, trusts the owner, drive not shared interactively | The batch invites and accepts for them by calling the sharing code of both instances. |
| Same stack, accepts by hand | Ordinary invitation. The user accepts when they want. |
| Same stack, blocked or past its terms deadline | Ordinary invitation, as today: the instance refuses it, and the owner sends an email instead if it has the address. |
| Another stack | Ordinary HTTP invitation, within the limit. The other instance decides how and when to answer. |

The batch finds local members with `LocalInstanceFromHost` ([lookup](../../model/sharing/sharing.go)).

### Checks for each local member

Calling the code directly skips the routes of the recipient, so the batch does their checks itself:

- The recipient is not blocked and not past its terms deadline, as the `CheckInstanceBlocked` and `CheckTOSDeadlineExpired` middlewares check on its `/sharings` routes.
- The recipient trusts the real owner (`IsTrustedMember`, [trust](../../model/sharing/trust.go)).
- Under the recipient's acceptance lock (`lockAcceptance`), the batch reloads the invitation and checks the sender, the sharing ID, the invitation state and the trust again. A user who opens the invitation at the same time waits for this lock, so the member is not accepted twice.
- The request saved on the recipient is cleaned as `PutSharing` does: `Reference`, `ShortcutID` and `MovedFrom` are reset.

### Code changes

1. **Invitation.** The HTTP sender and the batch build the member's invitation with the same code. It holds that member's drive token and state, and shows instance URLs only for the owner and that member. The batch then creates the request and the usual drive shortcut on the recipient.
2. **Answer.** `ProcessAnswer` is split into three steps: prepare the answer on the recipient, apply it on the owner, save the returned credentials on the recipient. The HTTP handler and the batch use the same owner step, so its checks stay: invitation validation, OAuth scopes, and the proof that a repeated answer comes from the invited instance. The batch checks this proof with the recipient's OAuth code instead of an HTTP refresh.
3. **One batch per sharing.** The batch takes a `LongOperation` lock with its own key, `sharings/<id>/batch`, so a single process runs it. It does not take `sharings/<id>`: replication and `Setup` use that lock, and the drive would stop syncing during the batch. Batches of other sharings run in parallel. A batch starts after the caller that added the members releases its own lock.
4. **Conflicts.** Each answer is saved on the current revision of the owner's sharing. On a conflict, the batch reloads the sharing and checks the member again. It keeps an answer that the user or another stack already gave, and skips a member whose invitation was revoked or replaced.
5. **Member list.** Batched answers no longer send the member list one by one. When the batch ends, it reloads the members and sends one round, outside its lock. Local members get it through `UpdateRecipients`, after the batch checks the owner and the credentials as the recipient's route does. Other stacks get the usual HTTP request. Answers given by hand or by another stack still send their own round, and adding members still sends the round it sends today.

### Recovery

- The owner write that adds the invitations also marks the batch as pending.
- A job starts the batch. A job alone does not survive a crash: the Redis broker removes it from the queue when a worker takes it ([broker](../../model/job/redis_broker.go)). So, before it works, each run schedules an `@in` trigger a few minutes later, as `retryWorker` does for replication ([replicator](../../model/sharing/replicator.go)), and removes it when nothing is pending. If the process stops, the trigger starts the batch again. If the batch is still running, the new run finds the lock taken and schedules the trigger again.
- The owner and the recipient are two separate writes. If the owner saved an answer and the process stopped before the recipient saved its credentials, the owner already shows the member as ready. On retry, the batch checks the recipient too:
  - Invitation still valid: finish the exchange with the existing rules for a lost answer.
  - Pair already complete: skip it and keep its shortcut.
  - Invitation revoked or replaced: this wins over the retry.
- A member that fails for a temporary reason is recorded, and the batch goes on with the others.
- The member-list round stays pending until it is sent, or until its failed deliveries are recorded for retry. Marking a round as sent keeps the changes that arrived during it.

## Consequences

- Trusted drive invitations between instances of the same stack use no HTTP, and their answers no longer conflict with each other.
- One member-list round per batch instead of one per answer.
- A slow external instance or a member who accepts by hand does not hold back the local members.
- The owner still writes the sharing document once per member, and this document grows with the members. Since one process owns the batch, it can later save several answers per write if this is too slow.

## Alternatives

- **Limit HTTP invitations only.** A smaller change, and useful for other stacks. But delivering an invitation only queues the auto-accept job on the recipient, so even invitations sent one by one can lead to answers at the same time later.
- **Batch member-list notifications** ([PR #5145](https://github.com/linagora/cozy-stack/pull/5145)). This removes the repeated rounds after the answers, but the answers still conflict on the owner before any notification is scheduled. The batch can use that scheduler once it exists.
- **Store members in separate documents** ([PR #5146](https://github.com/linagora/cozy-stack/pull/5146)). This also removes conflicts from manual and external answers, at the cost of a storage migration. The batch can be tried first with the current sharing documents.

## Verification

- Add a group of 100 trusted local members. Each member can read the drive with its rights and sees the final statuses. Expect no invitation or answer HTTP calls between local instances, and one member-list round for all their answers. Compare the total time and the owner write conflicts with the [org-drive fanout scenario](../../tests/load/ORG-DRIVE-FANOUT.md).
- Mix local members who auto-accept, local members who accept by hand, a blocked local member and an external member. The manual invitation stays pending, the blocked member gets no sharing or credentials, the external member completes the HTTP exchange, and the local members finish while the external instance is slow.
- Run two stack processes for the same sharing. Stop the batch after the owner write and before the recipient write. Retry with one invitation still valid and one revoked. The accepted member has working credentials and one shortcut, the revoked member has no access, and the other members get the final member list.
- Kill the process during a batch. The trigger starts the batch again, and it finishes.
