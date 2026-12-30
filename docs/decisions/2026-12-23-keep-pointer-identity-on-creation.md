## 2026-12-23, [Tech] Keep the pointer identity of a file the stack creates

- Decision: The code of the stack gives a file that is not created yet its `pointer` identity with `FileDoc.SetNewPointer`. The CouchDB indexer writes it on the creation only, so the ordinary VFS creates pointers on afero, Swift and S3. A request body, a clone, a copy or a shared replica still carries no identity.
- Decided by: Christophe Thiriot, on Matrix (2026-12-23), for the split of [#5746](https://github.com/linagora/cozy-stack/pull/5746).
- Why: the indexer clears the identity on every creation, which protects it from clients but also kept the stack from creating a pointer.
- Scope: `model/vfs`. Updates keep the identity of the stored file, as before.
