# ADR: Batch same-stack drive auto-accepts on the owner

## Status

Accepted

## Date

2026-12-04

## Context

When a group is added to a drive, all its members are invited at once, and every member who trusts the owner answers at once:

1. The owner starts one goroutine per new member, with no limit ([invitation](../../model/sharing/invitation.go)).
2. Each member who trusts the owner queues an auto-accept job ([auto-accept job](../../model/sharing/autoaccept_job.go)).
3. The job sends the answer to the owner over HTTP, even when both instances run on the same stack ([answer](../../model/sharing/oauth.go)).
4. The owner saves each answer in the sharing document. The answers can all start from the same revision, and `ProcessAnswer` retries a conflict only once (since [PR #5767](https://github.com/linagora/cozy-stack/pull/5767), the owner saves the answers one at a time, under a lock per sharing).
5. Each saved answer starts `Setup`, which takes the sharing lock and sends the member list to all the other members ([setup](../../model/sharing/setup.go)).

For a group of 100 members, that is 100 answers competing for one document, and up to 100 rounds of almost the same member list, each sent to all the other members.

## Decision

The owner accepts the trusted members of its own stack in one batch, one member at a time, without HTTP for the invitation and the answer. Other members keep the ordinary invitation.

| Member | What happens |
| --- | --- |
| Same stack, trusts the owner, added with a known Cozy URL | The batch invites and accepts for them by calling the sharing code of both instances. |
| Same stack, accepts by hand, or types their Cozy URL on the invitation page | Ordinary invitation. The user accepts when they want. |
| Same stack, blocked or past its terms deadline | Ordinary invitation, as today: the instance refuses it, and the owner sends an email instead if it has the address. |
| Another stack | Ordinary HTTP invitation, as today. The other instance decides how and when to answer. |

The batch finds local members with `LocalInstanceFromHost` ([lookup](../../model/sharing/sharing.go)).

### Pending members

- The owner marks each member that the batch handles, in the member's credentials on the owner, which are never sent to the recipients.
- `SendInvitations` marks, in one write, the local members with a known Cozy URL who trust the owner, before it sends the other invitations. A Cozy URL found later, when the member types it on the invitation page (`registerCozyURL`), never goes through it and clears a mark set before, so a drive shared interactively is never accepted by the batch.
- `SendInvitations` skips the marked members. Its callers run it again to repair failed invitations, and these repairs must not send the marked members an HTTP invitation while the batch works on them.
- A run handles the marked members only. A member loses its mark once both sides are saved, or when it falls back to the ordinary invitation or to its auto-accept job (see Recovery).

### Checks for each local member

Calling the code directly skips the routes of the recipient, so the batch does their checks itself:

- The recipient is not blocked and not past its terms deadline, as the `CheckInstanceBlocked` and `CheckTOSDeadlineExpired` middlewares check on its `/sharings` routes.
- The recipient trusts the real owner (`IsTrustedMember`, [trust](../../model/sharing/trust.go)).
- The batch creates the request first, then takes the recipient's acceptance lock (`lockAcceptance`). In this order, because `CreateRequest` takes the same lock when the request already exists, and the lock is not reentrant.
- Under the lock, the batch reloads the invitation and checks the sender, the sharing ID, the invitation state and the trust again. A user who opens the invitation at the same time waits for this lock, so the member is not accepted twice. If someone replaced the request in between, the check fails and the member counts as a failed attempt (see Recovery).
- The lock is held for the three answer steps below. It is a `ReadWrite` lock: with Redis it expires after 20 seconds and is not extended, so a slower step lets a user's Accept start a second answer. The `Accept` path has the same limit today while it waits for the HTTP answer. The batch steps are local and handle one member at a time, so they should stay well below it.

### Code changes

1. **Invitation.** The HTTP sender and the batch build the member's invitation with the same code. It holds that member's drive token and state, and shows instance URLs only for the owner and that member. The batch then creates the request and the usual drive shortcut on the recipient. The resets that `PutSharing` does before `CreateRequest` (`Reference`, `ShortcutID`, `MovedFrom`) move into `CreateRequest`, so both callers get them. Before its first member, the batch writes the drive tokens of all its members in one write, as `SendInvitations` does (`createInteractCodes`): written one by one, they wait for the lock of the share-interact permission, and in the fanout load run of 2026-12-17, 86 of 256 members gave up waiting.
2. **Answer.** `sendAnswer` is split around its HTTP call: prepare the answer on the recipient, then save the returned credentials on the recipient. The owner step is `processAnswer`: `ProcessAnswer` calls it then starts `Setup`, and the batch calls it alone. The HTTP handler and the batch use the same owner step, so its checks stay: the invitation state, the credentials, and for a repeated answer the proof that it comes from the invited instance (`checkIssuedByMember`). This proof stays an HTTP token refresh. In the batch it runs only when a crashed batch is retried, and it is the one HTTP call left in the answer.
3. **One batch per sharing.** The batch takes a `LongOperation` lock with its own key, `sharings/<id>/batch`. It does not take `sharings/<id>`: `Setup` and the org-groups job take that lock, and they would wait for the whole batch. Batches of other sharings run in parallel. A batch starts after the caller that added the members releases its own lock.
4. **The batch lock is best effort.** If its lease cannot be extended, the holder is not told and a second run can start. So each member step must be safe when two runs overlap: this is what the revision check on the owner and the acceptance lock on the recipient are for. With Redis, a run that finds the lock taken waits up to 20 seconds before it gives up. Without Redis, the in-memory lock waits with no limit: the second run starts once the first one ends, and handles only the members still marked.
5. **Conflicts.** Each answer is saved on the current revision of the owner's sharing. On a conflict, the batch reloads the sharing and checks the member again. It keeps an answer that the user or another stack already gave, and skips a member whose invitation was revoked or replaced.
6. **Member list.** Batched answers do not ask for a member-list round one by one. When the batch ends, it asks for one round, as every member change does in [ADR 018](https://github.com/linagora/cozy-stack/pull/5145). The round runs in its own job after a short window, outside the batch lock, and reads the current sharing. It goes over HTTP for local members too: one request per member and per round, and the checks of the route stay in one place. Answers given by hand or by another stack ask for their round in the same way. ADR 018 also makes sure that an older list arriving last is ignored.
7. **Worker.** The batch is a new reserved share worker, so an app cannot start it. Its message holds only the sharing ID. It checks its context between members. Its timeout is five minutes, to be set again from the time per member measured in the first load run.

### Recovery

- A recovery `@in` trigger, after the run timeout, is scheduled before the write that sets the marks, and the start trigger once they are saved: a crash right after this write, or a write slower than the start delay, still gets a run. A crash between the write that adds the members and `SendInvitations` leaves them not invited until a repair call of `SendInvitations`, as without the batch.
- A job starts the batch. A job alone does not survive a crash: the Redis broker removes it from the queue when a worker takes it ([broker](../../model/job/redis_broker.go)). So each run first checks that a member is marked, then schedules the next `@in` trigger, then works. The trigger deletes itself when it fires, so there is nothing to remove. A run that finds nothing marked does nothing, so stacked triggers cost one read each.
- Every call of `SendInvitations` that finds a marked member schedules a run, even when it marks no new member: its repair calls restart a lost chain.
- Known gap: a crash after a worker took the job and before the run scheduled the next trigger leaves the members marked until the next call of `SendInvitations` on this sharing. The same happens when the worker drops the job because the owner is blocked for unsigned terms ([worker](../../model/job/worker.go)). If it shows up, add a periodic sweep of the sharings with marked members.
- The owner and the recipient are two separate writes. If the owner saved an answer and the process stopped before the recipient saved its credentials, the owner already shows the member as ready, but the member is still marked, so the next run finds it. It checks the recipient too:
  - Invitation still valid: finish the exchange with the existing rules for a lost answer. Before it prepares the new answer, it deletes on the recipient the client of the first answer, which the owner holds in `Credentials[i].Client`, so that a revocation leaves no client behind. A crash before the owner write still leaves one unused client on the recipient, as today.
  - Pair already complete: skip it and keep its shortcut.
  - Invitation revoked or replaced: this wins over the retry.
- A member that fails loses its mark, and the batch goes on with the others. When the run ends, the members that failed, and only them, get the ordinary invitation, whose auto-accept job has its own retries. A member whose answer the owner has already saved gets the auto-accept job of its recipient instead, which finishes it as a lost answer over HTTP; if this job cannot be queued, the member keeps its mark for the recovery run. A blocked owner refuses the answers, so its members get the ordinary invitation.
- Each answer reloads the sharing. A member revoked and added again meanwhile keeps its slot with a new state: the run leaves it to its next pass, which creates its new drive token.
- A run ends by asking for the member-list round, then one write that clears the marks of the members it handled. Before it ends, it reloads the sharing and also handles the members marked while it worked. After a crash between the round and this write, the next run finds these pairs complete, skips them and asks for the round again: it is the full list. The trigger chain stops when no member is marked. There is no saved state per round; [ADR 018](https://github.com/linagora/cozy-stack/pull/5145) retries each failed delivery.

## Consequences

- Trusted drive invitations and answers between instances of the same stack use no HTTP, and batched answers no longer conflict with each other. Other writes on the owner's sharing can still conflict: answers given by hand or by another stack, and the status write that ends `SendInvitations`.
- One member-list round per batch instead of one per answer.
- A slow external instance or a member who accepts by hand does not hold back the local members.
- The owner still writes the sharing document once per member, and this document grows with the members. If this is too slow, the batch can later save several answers per write, under the same rule that two runs may overlap.

## Out of scope

- **A limit on parallel invitations to other stacks.** It is one line, `g.SetLimit(n)` in `SendInvitations`, and covers all its callers. But these callers wait for all the invitations: HTTP handlers, and the `share-group` worker with its 30-second timeout. With a limit, many slow instances make them wait several timeouts instead of one. It needs its own decision, with a value and maybe invitations sent from a job.

## Alternatives

- **Lock the owner step.** Take a lock around `ProcessAnswer` in the answer route. A small change that also removes the conflicts of manual and external answers. But each member still costs a job and HTTP calls, 100 answers queue on a lock that gives up after 20 seconds, and the member-list rounds stay. It can be added later for the answers that the batch does not cover. [PR #5767](https://github.com/linagora/cozy-stack/pull/5767) adds a narrower form of it: the lock covers only the save, and an answer gives up 8 seconds after its arrival.
- **Only batch the member-list rounds** ([ADR 018](https://github.com/linagora/cozy-stack/pull/5145)). This removes the repeated rounds, but the answers still use HTTP and still conflict on the owner. This ADR uses it for its own round.
- **Store members in separate documents** ([PR #5146](https://github.com/linagora/cozy-stack/pull/5146)). This also removes conflicts from manual and external answers, at the cost of a storage migration. The batch can be tried first with the current sharing documents.

## Verification

Load runs, compared with a run of the same fixture on master ([org-drive fanout scenario](../../tests/load/ORG-DRIVE-FANOUT.md)). They need two new measures: a counter of write conflicts on sharing documents, and request counts between local hosts for `PUT /sharings/:id`, `POST /sharings/:id/answer` and `PUT /sharings/:id/recipients`.

- Add a group of 100 trusted local members, with the context settings of the fanout guide (`max_members_per_sharing` above its default of 90). Each member can read the drive with its rights and sees the final statuses. Expect no invitation or answer calls between local instances, one member-list request per member for all their answers, and no conflict between batched answers. Record the total time and the time per member.
- Mix local members who auto-accept, local members who accept by hand, a blocked local member and an external member. The manual invitation stays pending, the blocked member gets no sharing or credentials, the external member completes the HTTP exchange, and the local members finish while the external instance is slow.

Go tests in `model/sharing` and `web/sharings`. The split answer steps let a test stop between two writes without killing a process:

- Owner step done, recipient step skipped, then the batch runs again. Invitation still valid: working credentials, one shortcut, and no client left from the first answer. Invitation revoked: no access. Pair complete: skipped.
- Members are added while a run works: the next run accepts them.
- A repair call of `SendInvitations` sends no HTTP invitation to a marked member.
- A member who types their Cozy URL on the invitation page gets no mark or loses it, and the batch does not accept for them.
- A manual answer is saved between the batch's load and its save: the batch keeps it, and the member has one OAuth client.
- A member is revoked between the batch's load and its save: the batch skips it, and the member has no credentials.
- The user accepts while the batch holds the acceptance lock: one acceptance, the same credentials on both sides.
- Two runs work on the same member: same result. With Redis, a run that finds the batch lock taken does no member work: the trigger of the run that holds it comes after it.
- A repeated answer from another instance is refused.
- A run stops after the member-list round and before it clears the marks: the next run skips the complete pairs and sends the round again.
- A member fails: it has an ordinary invitation and no mark. A member whose answer the owner saved fails: its recipient has an auto-accept job.

By hand, on two stack processes: kill one during a batch, and once right after the owner write that adds the members. The trigger starts the batch again, and it finishes.
