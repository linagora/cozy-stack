## 2026-12-16, [Architecture] The existing features keep their own capture of the Drive activity

- Decision: the shared drive digest, the Drive events of #5362, the public link events and the recents do not consume the capture of ADR 019 in its first version. The digest and the Drive events can move to it, each in a pull request of its own.
- Decided by: JF-Cozy, in a conversation on 2026-12-16, applied in [#5653](https://github.com/linagora/cozy-stack/pull/5653).
- Why: as consumers, each of them would change what it does today. The digest and the Drive events would also report copies and new notes, the per-link report needs the IP and the prepared downloads, and the recents are written on the instance of the person who acts.
- Scope: [ADR 019](../adr/019-adr-drive-activity-capture.md), `model/driveactivity`, `web/publiclinkevents`, `model/recents`. It answers the open questions of the ADR.
