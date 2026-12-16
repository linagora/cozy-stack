## 2026-12-16, [Architecture] The mail job of the sharing notifications sends its mails itself

- Decision: the job composes and sends the mails, as the expired link report does, and does not push them to the `sendmail` worker.
- Decided by: JF-Cozy (author), in an agent session on 2026-12-16.
- Why: `sendmail` cannot embed the avatars, and its message, with the names and emails of the people, stays in `io.cozy.jobs`, which apps can read.
- Scope: [ADR 016](../adr/016-adr-drive-notifications.md), point 7.
