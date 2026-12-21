## 2026-12-21, [Architecture] The same-stack batch tries each member once, with no setting

- Decision: the batch of ADR 014 is on for every drive, with no setting. `SendInvitations` sets its marks, not each write that adds members. The batch tries each member once: a member that fails gets the ordinary invitation, or the auto-accept job of its recipient when the owner has already saved its answer.
- Decided by: Anton Shepilov, on 2026-12-21, in [#5727](https://github.com/linagora/cozy-stack/pull/5727).
- Why: a setting would only serve the load runs, which compare with the earlier runs on master instead. One place for the marks and the existing retries of the HTTP path keep the batch small, with no attempt counter.
- Scope: `model/sharing` (`SendInvitations`, `AcceptLocalMembers`), the `share-batch-accept` worker, ADR 014.
