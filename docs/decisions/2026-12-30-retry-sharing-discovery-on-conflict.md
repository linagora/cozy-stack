## 2026-12-30, [Tech] Sharing discovery retries only the owner's save

- Decision: After sending the invitation, discovery retries a conflicting save up to three times. It applies the address and clears the batch mark only if the same invitation is still pending and the member's identity, address, status and access have not changed.
- Decided by: Codex, 2026-12-30, pending maintainer review.
- Why: Setting up another member can save a trigger while discovery is waiting for the recipient. This caused an [HTTP 400 in the multi-member system test](https://github.com/linagora/cozy-stack/actions/runs/52792499606/job/163409096390). Retrying the local save preserves the trigger and avoids sending the invitation twice.
- Scope: `model/sharing` (`registerCozyURL`).
