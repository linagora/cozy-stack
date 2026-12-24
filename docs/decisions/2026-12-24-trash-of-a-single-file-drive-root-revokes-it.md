## 2026-12-24, [Product] A drive trash of a single-file drive root revokes the drive

- Decision: A drive `trash` of a pointer that is the root of a single-file drive puts it in the trash, and the VFS then revokes the drive, as for any trashed root of a sharing. This is accepted, and not made reversible. A later drive `restore` finds no drive and changes nothing; a personal `restore` takes the file out of the trash as a personal pointer.
- Decided by: Crash-- (CTO), 2026-12-24, on R2 of Christophe Thiriot's second review of [#5750](https://github.com/linagora/cozy-stack/pull/5750).
- Why: the revocation on trash is the rule of the sharings of the stack; a special case for pointers would change it.
- Consequences:
  - when someone trashes the document in Docs, the side service sends a drive `trash`, and the drive is revoked;
  - restoring the document in Docs brings back neither the drive nor the pointer: the drive `restore` finds no drive;
  - the revocation itself publishes no event of the file. The members lose the access of the drive in Docs through the `sharing.member.removed` events the revocation emits for each member (the next PR of the series); until it ships, nothing tells Docs.
- Scope: drive commands in `model/pointer`. Tested with a sharing made by `Sharing.Create`, which references the root.
