## 2026-12-16, [Product] The sharing notifications do not purge the public link events

- Decision: the public link events are still never deleted: their purge, when a link is deleted or after it expired, is not part of the sharing notifications.
- Decided by: JF-Cozy (author), in an agent session on 2026-12-16.
- Why: the issue does not need it, and the purge does not depend on the notifications, so it can come later in a PR of its own.
- Scope: [ADR 016](../adr/016-adr-drive-notifications.md), point 4, `io.cozy.public_links.events`.
