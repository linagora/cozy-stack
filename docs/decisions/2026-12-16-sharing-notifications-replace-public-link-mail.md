## 2026-12-16, [Product] The sharing notifications replace only the public link mail of `sharing-file-changed`

- Decision: once the flag `drive.sharing-activity.enabled` is on for an instance, the `sharing-file-changed` mail of the files and folders added through a public link is not sent there. The one of the synchronized shares stays as today, where `sharing_notifications.enabled` is on, so the category, its template and this setting stay.
- Decided by: JF-Cozy (author), in an agent session on 2026-12-16.
- Why: the new notifications do not cover the synchronized shares, which would be left with no mail at all.
- Scope: [ADR 016](../adr/016-adr-drive-notifications.md), point 9, `model/sharing/notification.go`.
