# ADR 018: Batch the sharing member list

## Status

Proposed

## Date

2026-11-02

## Context

After a change to the members of a sharing (accept, add, revoke, read-only, group change), the owner sends the full member list to every recipient with `NotifyRecipients`. 13 places in the code call it.

- When a group of N members auto-accepts, each accept sends the list to every recipient: up to N × N requests, each one carrying all N members.
- 12 of the 13 calls start a goroutine with a copy of the sharing. It waits 3 seconds, then sends that copy, one request per recipient, one after the other. The copy can already be outdated, and a restart during the wait loses it.
- The last call is in the member setup. It holds the sharing lock while it waits 3 seconds and sends. Other setups wait for the lock, and after 20 seconds they give up without an error, skipping the whole setup of their member. So recipients often keep an outdated member list. The org drive fanout load test sees it: recipient member lists can stay unresolved.
- Lists sent in parallel can arrive out of order, so an older list can arrive last and put statuses back.

The stack already batches work without a trigger document: the drive activity digest ([ADR 010](010-adr-drive-activity-digest.md)) and the drive usage report (`model/driveusage`) open a window with a Redis `SetNX` key, and only the call that opens it schedules an `@in` trigger.

[ADR 014](https://github.com/linagora/cozy-stack/pull/5522) accepts the trusted members of the owner's stack in one batch. It asks for its member list round here.

## Decision

Every change to the members asks for a member list round. The rounds of a sharing are batched in a window of 3 seconds, and each round sends the current list.

### Window

- `NotifyRecipients` no longer sends. It sets a key per sharing with `SetNX` and a TTL of one window. Only the call that sets the key schedules an `@in` trigger, for the end of the window plus a small margin. Other calls in the window do nothing more: the round reads their change.
- If the trigger cannot be created, the key is deleted, so the next change opens a new window.
- The window starts at the first call, not the last one. The list is late by at most one window, even when changes never stop.
- The window is a fixed 3 seconds, the wait used today. There is no setting.
- Without Redis (one stack process: dev, tests), an in-memory key does the same.

### Round

- The trigger starts a `share-members` job. Its message is the sharing ID, nothing else. The worker is reserved, like the other `share-*` workers, so an app cannot push it and skip the window.
- The job deletes the window key first, then loads the sharing. A change saved after this point opens a new window, so no change is missed.
- It sends the list to each active recipient, a few requests at a time. There is no `except` member anymore: when two members accept in the same window, both need the new list.
- It refreshes tokens one at a time. On a conflict, it reloads the sharing and saves the new token only if the member is still active and has the same OAuth client. Otherwise it drops the token, so a revoked member gets no credentials back.
- When a recipient fails, the job pushes a job for that recipient only. That job reloads the sharing and sends the current list. Answers that will not change on a retry (a 4xx other than an expired token) are logged and not retried.
- The worker has `MaxExecCount: 3`. A round does not fail when a recipient fails, so only the job of one recipient is retried, and the job system keeps the count.

### Order of lists

- Rounds are not locked: a long round can overlap the next one, and a retry can arrive late.
- So each list carries the revision number of the sharing it was read from (the number before the dash in `_rev`). The recipient ignores a list older than the last one it applied.
- An owner of an older version sends no number: the list is applied as today. A recipient of an older version ignores the number.

### Failures

- The `@in` trigger is a CouchDB document, so destroying the instance removes it (`removeTriggers`). The window key expires by itself.
- The scheduler skips an `@in` trigger whose worker is unknown: during a rolling upgrade, a stack of the new version takes it 10 seconds later. It drops it once it is a day late, which clears what a rollback leaves. Today it returns on this error, so such a trigger stops the poll every 10 seconds. This ships one release before the first `share-members` trigger, so neither an upgrade nor a rollback can block the poll.
- If Redis fails when setting the key, the error is logged. Jobs go through Redis too, so a normal job would fail the same way. The next change sends the list again.
- The stack logs, for each round, how late it ran and how many recipients failed.

### Volume

- A group of 100 members whose answers arrive over 30 seconds: about 10 rounds of 100 requests, instead of up to 10,000.
- A single change: one round, about 3 seconds later, as today.

## Consequences

- Recipients see member list changes about 3 seconds late, as today: each run already waits 3 seconds. The difference is that the latest list now arrives, after at most 3 retries per recipient.
- A revoked member is told by the revocation, not by the member list, so this does not delay it. Only the member list sent to the other recipients waits for the window.
- The time spent on member lists grows with the number of members, not with members × changes.
- Recipients store the revision number of the last member list they applied.
- Each window writes and deletes one trigger document per sharing.
- Tests that expect the member list right away run the job directly.
- The member setup still gives up without an error when it waits more than 20 seconds for the lock. It happens less, as the setup no longer waits and sends while holding the lock. Fixing it is left for another change.

## Alternatives

- **A batched job in the scheduler** (`job.PushBatched`, the first version of this ADR). Any worker could batch by key, with payloads. It needs its own sorted set and Lua script in the scheduler, its own cleanup when an instance is destroyed, and its own handling of failing batches in the poll. No second user needs it today: the activity digest and file search ([ADR 008](008-adr-server-side-file-search-v2.md)) already batch in their own way. It can come when one does.
- **One round at a time per sharing.** `pkg/lock` cannot try a lock without waiting, and a `ReadWrite` lock expires after 20 seconds, which a round to 100 recipients can take. The revision number makes overlapping rounds safe instead.
- **Retry the whole round.** One failing recipient would repeat the requests to all the others, and each round would wait for it again.

## Open questions

- Should the first change of a window be sent right away, and only the next ones batched? It would remove the delay for single changes. It can be added later without changing the callers.
