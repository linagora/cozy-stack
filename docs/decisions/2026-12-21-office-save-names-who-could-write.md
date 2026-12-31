## 2026-12-21, [Product] An Office save names the people who opened the document with the right to write

- Decision: each save of an Office document gives one `updated` event per person who opened the editing session with the right to write, the owner of the instance included, even if their editor never reached the document server. Someone who can only read the document is not named. The notifications leave the owner out, as they do for any event.
- Decided by: JF-Cozy, in a conversation on 2026-12-21, applied in [#5733](https://github.com/linagora/cozy-stack/pull/5733)
- Why: the stack gives the document server no user id, so its callback names nobody, and the right to write is the closest the stack knows when the document opens. Naming the person who edited needs an id for each opening, signed in the token of the config (`editorConfig.user.id`), and the `users` field of the callback: not done in this version.
- Scope: [ADR 016](../adr/016-adr-drive-notifications.md) (point 2), [ADR 019](../adr/019-adr-drive-activity-capture.md), `model/office`. The recents still credit everyone who opened the session.
