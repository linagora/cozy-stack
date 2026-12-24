## 2026-12-24, [Product] A personal pointer is never restored into a shared drive

- Decision: When a personal command takes a pointer out of the trash (a `restore`, or an `ensure` with `trashed: false`), the stack computes the folder `vfs.RestoreFile` would restore it in: the folder it was trashed from, or for a pointer trashed with its folder, that folder's place. When that folder, or the closest of its ancestors that exists, is in a shared drive the instance owns now, or cannot be told, the pointer goes to the folder of the app (`magic_folder`) instead.
- Decided by: Crash-- (CTO), 2026-12-24, on the major finding of review B r7 and R2 of Christophe's second review of [#5748](https://github.com/linagora/cozy-stack/pull/5748).
- Why: restored into the drive, its members would see the title of a document they may not read.
- Scope: personal commands in `model/pointer`. A drive `restore` still restores into the drive. A placement that changes between the check and the restore is not guarded.
