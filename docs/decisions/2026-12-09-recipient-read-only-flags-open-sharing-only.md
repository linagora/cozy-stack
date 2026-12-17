## 2026-12-09, [Product] A recipient changes read-only flags only on an open sharing or a drive

- Decision: on a classic sharing that is not open, a recipient can only make themselves read-only; any other delegated change of a read-only flag gets a 403. On an open sharing or a drive, a read-only member can't change the flags or add recipients. The owner refuses `PUT /sharings/:id/recipients`.
- Decided by: agent (GHSA-ccr6-j36j-w6jm); the self-downgrade by Anton Shepilov, in a session with an agent (Claude Code), 2026-12-10.
- Why: every read-write recipient holds `io.cozy.sharings` on the owner for the replication, and a member made read-only keeps it for an hour, so without the check any of them could promote or demote the other members; the Drive sharing panel lets a member pick a role on their own row, so making oneself read-only stays allowed.
- Scope: `POST` and `DELETE /sharings/:id/recipients/:index/readonly`, `POST /sharings/:id/recipients/delegated` on an open sharing, and `PUT /sharings/:id/recipients` on the owner.
