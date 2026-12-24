## 2026-12-24, [Product] A drive trash of a single-file drive root revokes the drive

- Decision: A drive `trash` of a pointer that is the root of a single-file drive puts it in the trash, and the VFS then revokes the drive, as for any trashed root of a sharing. This is accepted, and not made reversible. A later drive `restore` finds no drive and changes nothing; a personal `restore` takes the file out of the trash as a personal pointer.
- Decided by: Crash-- (CTO), 2026-12-24, on R2 of Christophe Thiriot's second review of [#5750](https://github.com/linagora/cozy-stack/pull/5750).
- Why: the revocation on trash is the rule of the sharings of the stack; a special case for pointers would change it.
- Scope: drive commands in `model/pointer`. Tested with a sharing made by `Sharing.Create`, which references the root.
