## 2026-12-09, [Product] A recipient changes read-only flags only on an open sharing or a drive

- Decision: on a classic sharing that is not open, only the owner's own apps can add or remove the read-only flag of a member; a delegated call from a recipient gets a 403. Open sharings and shared drives keep their rules.
- Decided by: agent (GHSA-ccr6-j36j-w6jm), to be confirmed by the cozy-stack maintainer who reviews the PR.
- Why: every read-write recipient holds `io.cozy.sharings` on the owner for the replication, so without the check any of them could promote or demote the other members; adding recipients already has this rule.
- Scope: `POST` and `DELETE /sharings/:id/recipients/:index/readonly`.
