## 2026-12-16, [Architecture] The journal of the sharing notifications is kept 15 days, mailed or not

- Decision: the purge deletes every document of the journal older than 15 days, mailed or not. It runs every day while documents remain, and schedules the mail job when some are not mailed yet and none is pending.
- Decided by: JF-Cozy (author), in an agent session on 2026-12-16, after a [review comment](https://github.com/linagora/cozy-stack/pull/5652#discussion_r4944893220) of Anton Shepilov.
- Why: one duration for all, a week of margin after a weekly digest, and no names or emails kept forever when the mails never go out.
- Scope: [ADR 016](../adr/016-adr-drive-notifications.md), points 4 and 7, `io.cozy.sharings.activity`.
