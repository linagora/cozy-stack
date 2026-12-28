## 2026-12-29, [Product] Name a member of a drive by her instance, her e-mail as a fallback

- Decision: the side services know a member of a shared drive by her instance (the host of `member`), and by her `email` only while she has no instance. The stack publishes no `com.twake.drive.sharing.member.removed.v1` for an entry revoked while another ready entry of the same drive has the same instance: the person keeps her access through that entry.
- Decided by: Crash-- (CTO), 2026-12-28, on the review of [#5754](https://github.com/linagora/cozy-stack/pull/5754). It departs from his platform rule of 16/12, which names a person by her uuid, nickname and e-mail: the member events carry neither the uuid nor the nickname, and the instance is what the stack has for every member who accepted.
- Why: both side services skipped a member without an e-mail, so a person invited by her Twake address alone never got the document. With the instance as the key, the revocation of one of two entries of the same person would take her access away while she is still in the drive.
- Limits:
  - A person who accepts a second entry of the same drive is told as `member.added` with the `read_only` of that entry: the side service gives her the right of the last entry told, not the widest of the two.
  - When one of two entries is revoked, nothing is told: she keeps in the app the right the last told entry gave, which may be wider than the entry left in the drive.
- Scope: `model/sharing` (the key, and the removal not told).
