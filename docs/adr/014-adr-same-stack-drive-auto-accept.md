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

The owner accepts the trusted members of its own stack in one batch, one member at a time, without HTTP for the invitation and the answer. Other members keep the ordinary invitation.

| Member | What happens |
| --- | --- |
| Same stack, trusts the owner, drive not shared interactively | The batch invites and accepts for them by calling the sharing code of both instances. |
| Same stack, accepts by hand | Ordinary invitation. The user accepts when they want. |
| Same stack, blocked or past its terms deadline | Ordinary invitation, as today: the instance refuses it, and the owner sends an email instead if it has the address. |
| Another stack | Ordinary HTTP invitation, as today. The other instance decides how and when to answer. |

The batch finds local members with `LocalInstanceFromHost` ([lookup](../../model/sharing/sharing.go)).

### Checks for each local member

Calling the code directly skips the routes of the recipient, so the batch does their checks itself:

- The recipient is not blocked and not past its terms deadline, as the `CheckInstanceBlocked` and `CheckTOSDeadlineExpired` middlewares check on its `/sharings` routes.
- The recipient trusts the real owner (`IsTrustedMember`, [trust](../../model/sharing/trust.go)).
- The batch creates the request first, then takes the recipient's acceptance lock (`lockAcceptance`). In this order, because `CreateRequest` takes the same lock when the request already exists, and the lock is not reentrant.
- Under the lock, the batch reloads the invitation and checks the sender, the sharing ID, the invitation state and the trust again. A user who opens the invitation at the same time waits for this lock, so the member is not accepted twice. If someone replaced the request in between, the check fails and the member counts as a failed attempt (see Recovery).
- The lock is held for the three answer steps below.

### Code changes

1. **Invitation.** The HTTP sender and the batch build the member's invitation with the same code. It holds that member's drive token and state, and shows instance URLs only for the owner and that member. The batch then creates the request and the usual drive shortcut on the recipient. The resets that `PutSharing` does before `CreateRequest` (`Reference`, `ShortcutID`, `MovedFrom`) move into `CreateRequest`, so both callers get them.
2. **Answer.** `sendAnswer` is split around its HTTP call: prepare the answer on the recipient, then save the returned credentials on the recipient. `ProcessAnswer` stays the owner step, and its caller starts `Setup`. The HTTP handler and the batch use the same owner step, so its checks stay: the invitation state, the credentials, and for a repeated answer the proof that it comes from the invited instance (`checkIssuedByMember`). This proof stays an HTTP token refresh. In the batch it runs only when a crashed batch is retried, and it is the one HTTP call left in the answer.
3. **One batch per sharing.** The batch takes a `LongOperation` lock with its own key, `sharings/<id>/batch`. It does not take `sharings/<id>`: `Setup` and the org-groups job use that lock for their member-list rounds, and they would wait for the whole batch. Batches of other sharings run in parallel. A batch starts after the caller that added the members releases its own lock.
4. **The batch lock is best effort.** If its lease cannot be extended, the holder is not told and a second run can start. So each member step must be safe when two runs overlap: this is what the revision check on the owner and the acceptance lock on the recipient are for. A run that finds the lock taken waits up to 20 seconds before it gives up.
5. **Conflicts.** Each answer is saved on the current revision of the owner's sharing. On a conflict, the batch reloads the sharing and checks the member again. It keeps an answer that the user or another stack already gave, and skips a member whose invitation was revoked or replaced.
6. **Member list.** Batched answers no longer send the member list one by one. When the batch ends, it reloads the sharing and sends one round with `notifyRecipients`, outside its lock, as the org-groups job does ([org groups](../../model/sharing/org_groups.go)). The round goes over HTTP for local members too: one request per member and per batch, and the checks of the route stay in one place. Answers given by hand or by another stack still send their own round. Such a round can arrive after the batch's round with an older list, so `NotifyRecipients` reloads the sharing just before it sends.
7. **Worker.** The batch is a new reserved share worker, so an app cannot start it. Its message holds only the sharing ID. It checks its context between members. Its timeout is set from the time per member measured in the first load run.

### Recovery

- The owner write that adds the invitations also marks the batch as pending. An `@in` trigger for the batch is scheduled before this write, so a crash right after the write still starts the batch.
- A job starts the batch. A job alone does not survive a crash: the Redis broker removes it from the queue when a worker takes it ([broker](../../model/job/redis_broker.go)). So each run first checks that something is pending, then schedules the next `@in` trigger, then works. The trigger deletes itself when it fires, so there is nothing to remove. `debounceGroupPropagation` shows how to avoid stacking these triggers ([propagation](../../model/orgdirectory/propagation.go)).
- Known gap: a crash after a worker took the job and before the run scheduled the next trigger leaves the batch pending until the next member change on this sharing. The same happens when the worker drops the job because the owner is blocked for unsigned terms ([worker](../../model/job/worker.go)). If it shows up, add a periodic sweep of the pending sharings.
- The owner and the recipient are two separate writes. If the owner saved an answer and the process stopped before the recipient saved its credentials, the owner already shows the member as ready. On retry, the batch checks the recipient too:
  - Invitation still valid: finish the exchange with the existing rules for a lost answer.
  - Pair already complete: skip it and keep its shortcut.
  - Invitation revoked or replaced: this wins over the retry.
- A member that fails is recorded, and the batch goes on with the others. Retries use a growing delay. After a few attempts, the member falls back to the ordinary invitation and is no longer pending, so the trigger does not fire forever.
- The pending mark is cleared after the member-list round was tried. The round is the full list, so a recovered run just sends it again. There is no saved state per round or per delivery; [PR #5145](https://github.com/linagora/cozy-stack/pull/5145) can add retries per delivery.

## Consequences

- Trusted drive invitations and answers between instances of the same stack use no HTTP, and batched answers no longer conflict with each other. Other writes on the owner's sharing can still conflict: answers given by hand or by another stack, and the status write that ends `SendInvitations`.
- One member-list round per batch instead of one per answer.
- A slow external instance or a member who accepts by hand does not hold back the local members.
- The owner still writes the sharing document once per member, and this document grows with the members. If this is too slow, the batch can later save several answers per write, under the same rule that two runs may overlap.

## Out of scope

- **A limit on parallel invitations to other stacks.** It is one line, `g.SetLimit(n)` in `SendInvitations`, and covers all its callers. But these callers wait for all the invitations: HTTP handlers, and the `share-group` worker with its 30-second timeout. With a limit, many slow instances make them wait several timeouts instead of one. It needs its own decision, with a value and maybe invitations sent from a job.

## Alternatives

- **Lock the owner step.** Take a lock around `ProcessAnswer` in the answer route. A small change that also removes the conflicts of manual and external answers. But each member still costs a job and HTTP calls, 100 answers queue on a lock that gives up after 20 seconds, and the member-list rounds stay. It can be added later for the answers that the batch does not cover.
- **Batch member-list notifications** ([PR #5145](https://github.com/linagora/cozy-stack/pull/5145)). This removes the repeated rounds after the answers, but the answers still conflict on the owner before any notification is scheduled. The batch can use that scheduler once it exists.
- **Store members in separate documents** ([PR #5146](https://github.com/linagora/cozy-stack/pull/5146)). This also removes conflicts from manual and external answers, at the cost of a storage migration. The batch can be tried first with the current sharing documents.

## Verification

Load runs, compared with a run of the same fixture on master ([org-drive fanout scenario](../../tests/load/ORG-DRIVE-FANOUT.md)). They need two new measures: a counter of write conflicts on sharing documents, and request counts between local hosts for `PUT /sharings/:id`, `POST /sharings/:id/answer` and `PUT /sharings/:id/recipients`.

- Add a group of 100 trusted local members, with the context settings of the fanout guide (`max_members_per_sharing` above its default of 90). Each member can read the drive with its rights and sees the final statuses. Expect no invitation or answer calls between local instances, one member-list request per member for all their answers, and no conflict between batched answers. Record the total time and the time per member.
- Mix local members who auto-accept, local members who accept by hand, a blocked local member and an external member. The manual invitation stays pending, the blocked member gets no sharing or credentials, the external member completes the HTTP exchange, and the local members finish while the external instance is slow.

Go tests in `model/sharing` and `web/sharings`. The split answer steps let a test stop between two writes without killing a process:

- Owner step done, recipient step skipped, then the batch runs again. Invitation still valid: working credentials and one shortcut. Invitation revoked: no access. Pair complete: skipped.
- A manual answer is saved between the batch's load and its save: the batch keeps it, and the member has one OAuth client.
- A member is revoked between the batch's load and its save: the batch skips it, and the member has no credentials.
- The user accepts while the batch holds the acceptance lock: one acceptance, the same credentials on both sides.
- Two runs work on the same member: same result. A run that finds the batch lock taken does no member work and leaves a trigger.
- A repeated answer from another instance is refused.
- The member-list round fails: the batch stays pending and the next run sends the round again.
- A member keeps failing: after the attempt limit it has an ordinary invitation and the batch is no longer pending.

By hand, on two stack processes: kill one during a batch, and once right after the owner write that adds the members. The trigger starts the batch again, and it finishes.
