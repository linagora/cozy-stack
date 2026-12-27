## 2026-12-28, [Tech] The owner gives up on an answer before the member does

- Decision: the owner saves the answers of a sharing one at a time, and stops waiting to save one 8 seconds after its arrival, with a 503. The save of the invitation statuses keeps the wait of the lock (20 seconds with Redis).
- Decided by: an agent session (Claude Code), 2026-12-28, to be confirmed by Crash-- (CTO), after the reviews of Christophe Thiriot and Anton Shepilov on [#5767](https://github.com/linagora/cozy-stack/pull/5767).
- Why: the member gives up after 10 seconds. A later 503 is never read, and a later save goes to an answer the member has given up on. A longer timeout on the member's side would not help members on older stacks.
- Scope: `model/sharing` (`ProcessAnswer`, `saveAnswer`).
