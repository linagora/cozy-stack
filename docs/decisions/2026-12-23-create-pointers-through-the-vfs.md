## 2026-12-23, [Tech] Create the pointers through the ordinary VFS

- Decision: Remove the Afero-only creation primitive of personal pointers. Pointers are created through the ordinary VFS of every backend with `FileDoc.SetNewPointer` ([Keep the pointer identity of a file the stack creates](2026-12-23-keep-pointer-identity-on-creation.md)).
- Decided by: not decided yet. Proposed by the agent that wrote the PR, after the reviews of [#5747](https://github.com/linagora/cozy-stack/pull/5747); Crash-- (CTO) and Christophe Thiriot confirm or reject it.
- Why: the primitive had no caller, and only worked on a local disk with an in-memory lock.
- Scope: replaces [Keep local pointer storage after an unconfirmed create](2026-12-22-keep-unconfirmed-pointer-storage.md). The CouchDB helpers it used stay.
