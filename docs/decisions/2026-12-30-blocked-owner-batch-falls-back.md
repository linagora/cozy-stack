## 2026-12-30, [Architecture] The batch of a blocked owner falls back to the ordinary invitation

- Decision: when the owner of a drive is blocked at the time a batch run reaches a member, the member gets the ordinary invitation, as when the owner is blocked at the time of marking. The run does not wait for the owner with its marks kept.
- Decided by: Anton Shepilov, on 2026-12-30, in the review of [#5727](https://github.com/linagora/cozy-stack/pull/5727).
- Why: waiting would schedule a run every 6 minutes for as long as the owner stays blocked. The ordinary invitation gives these members the same path as without the batch.
- Scope: `model/sharing` (`acceptLocalMember`), ADR 014.
