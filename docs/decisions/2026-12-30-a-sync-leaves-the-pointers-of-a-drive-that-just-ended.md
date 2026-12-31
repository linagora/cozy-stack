## 2026-12-30, [Product] A sync leaves the pointers of a drive that just ended

- Decision: a personal `sync` does not remove a pointer it does not want when the pointer is under the root of a drive of the instance (a folder of the root included) that ended less than two days before the `asOf` of the sync, or after it. The other removals of the sync and the `remove` commands do not change. As a drive of the owner becomes inactive, the mark `drive-ended:<sharing id>` in `io.cozy.pointers.syncs` keeps the time it ended and the ID of its root, so a drive kept revoked (by its reference) has it too. Its deletion keeps that time, the one already told for a drive deleted since ([Tell a drive ended](2026-12-29-tell-a-drive-ended-to-the-side-service.md)). The marks are read only when the sync has a pointer to remove that it does not want. A mark kept before the root was covers nothing.
- Decided by: agent (cozy-stack pointer session), to be confirmed by Crash-- (CTO).
- Why: the side service learns that a drive ended at its night pass. Until then its inventory still counts the documents of the drive there, while the stack sees the root as a personal folder. A sync read in between removed the pointers, and the side service then gave the documents back to the owner in its own folder: the files moved. A pointer kept stays where it is, as a later `ensure` updates the personal pointer it finds.
- Why two days: a drive ended just after the night pass is read at the next one, about a day later. The sync of that pass can come just after one day, or a pass can be missed. A pointer kept a day more costs nothing; removed too early, its file moves.
- Limits:
  - A side service that has not read the end within two days: the next sync removes the pointers, as before.
  - A document removed in the side service in the meantime, whose `remove` was lost, keeps its pointer until the two days are over.
  - The mark is written after the drive is saved inactive: when that write fails, the drive is kept revoked without it, and this rule does not cover it.
  - The state of a drive kept revoked is still dated at the read, as before.
  - Possible follow-up: publish `ended` at the revocation, not only on a `describe`, so that the side service learns it at once.
- Scope: `model/pointer` (the sync and the mark of an ended drive) and `model/sharing` (the mark written as the drive becomes inactive).
