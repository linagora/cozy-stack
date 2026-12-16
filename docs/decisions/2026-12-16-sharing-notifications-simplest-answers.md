## 2026-12-16, [Product] The first version of the sharing notifications takes the simplest answers

- Decision: the defaults are the same for everyone, where `sharing_notifications.enabled` is on too. The digest has no CSV file. An organization drive notifies nobody. The mails name the person when they are known. The owner of a shared drive is notified of the activity on a public link made by a member.
- Decided by: JF-Cozy (author), [comment on the issue](https://github.com/linagora/twake-drive/issues/4706#issuecomment-7766205138).
- Why: a first version to iterate on, without a statistics file or an exception per context.
- Scope: [ADR 016](../adr/016-adr-drive-notifications.md), the notifications and their dialog in Drive.
