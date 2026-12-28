## 2026-12-29, [Product] Tell a member removed from a drive whatever the apps of its owner

- Decision: with `pointers.member_events` set, the owner of a shared drive publishes `com.twake.drive.sharing.member.removed.v1` when the drive holds a pointer of a mime type of a configured side service, whether or not an app of the instance still declares it. An addition and a change of the read-only flag keep that check of the apps.
- Decided by: Crash-- (CTO), 2026-12-28, on the review of [#5754](https://github.com/linagora/cozy-stack/pull/5754).
- Why: the side service gave the member the documents while the app was there. Once the owner uninstalls it, a removal no one tells leaves her that access. A removal too many costs nothing, a lost one leaves an access.
- Scope: `model/sharing` (one read of the pointers for the additions, one for the removals, on the same sharing) and `model/pointer` (the read without the apps).
