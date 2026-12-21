## 2026-12-21, [Architecture] The journal of the sharing notifications groups the actions in windows of 5 minutes

- Decision: the notifications group the actions per sharing or link in a window of their own, `drive_activity.journal_window` in the context, 5 minutes by default, and not in `drive_activity.window` (30 seconds).
- Decided by: JF-Cozy, in a conversation on 2026-12-21, applied in [#5732](https://github.com/linagora/cozy-stack/pull/5732).
- Why: fewer documents in the journal, and a person who reads for 10 minutes is not counted 20 times. An instant mail can leave up to 10 minutes after the action.
- Scope: [ADR 016](../adr/016-adr-drive-notifications.md), point 4, and `model/sharingactivity`. The shared drive digest keeps its window.
