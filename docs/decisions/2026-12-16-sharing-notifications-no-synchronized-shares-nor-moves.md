## 2026-12-16, [Product] The sharing notifications support neither the synchronized shares nor the instance moves

- Decision: none of the five notifications covers the synchronized shares, where each recipient has their own copy: they cover public links and shared drives only. When an instance moves to another stack, the activity still to mail does not follow it.
- Decided by: Anton Shepilov, relayed by JF-Cozy in a [comment on the issue](https://github.com/linagora/twake-drive/issues/4706#issuecomment-7768610468).
- Why: the ADRs and the implementation do not need to support these two cases.
- Scope: [ADR 016](../adr/016-adr-drive-notifications.md), points 1 and 4, the notifications and the export and import of an instance.
