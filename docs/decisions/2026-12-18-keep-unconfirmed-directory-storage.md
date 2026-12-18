## 2026-12-18, [Tech] Keep local directory storage after an unconfirmed create

- Decision: Afero preserves the directory path when a direct CouchDB create fails without a confirmed rejection, even if this can leave an unindexed path.
- Decided by: repository owner, private coordination chat, 2026-12-18.
- Why: CouchDB can commit before Stack receives the create response, and an immediate lookup cannot rule out a write still in flight.
- Scope: Afero directory creation with the direct CouchDB indexer. The CouchDB route must not replay writes after an uncertain result: a conflict from a replay does not describe the first attempt. No change to compound sharing writes, orphan cleanup, or reuse of existing directories.
