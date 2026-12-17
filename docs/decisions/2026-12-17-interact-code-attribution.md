## 2026-12-17, [Tech] An ordinary sharing's interact code can identify its member

- Decision: for [request attribution](2026-12-17-drive-actor-before-proxy.md), a valid interact code of an ordinary sharing names an accepted member with a known domain; a drive's interact code alone gives no named attribution.
- Decided by: doubleface (Docs integration), accepting [the review of #5682](https://github.com/linagora/cozy-stack/pull/5682#discussion_r4962593869) on 2026-12-17.
- Why: a member can edit a regular shared item with their own interact code, whereas a drive proxy may use one on behalf of someone else.
- Scope: attribution only; existing permissions and legacy request actors are unchanged.
