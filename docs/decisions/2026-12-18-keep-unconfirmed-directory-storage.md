## 2026-12-18, [Tech] Keep local directory storage after an unconfirmed create

- Decision: Afero removes the new directory when the direct CouchDB create was not sent or was explicitly rejected. It preserves the path when the outcome is unknown, even if this can leave an unindexed path.
- Decided by: repository owner, private coordination chat, 2026-12-18.
- Why: CouchDB can commit before Stack receives the create response, and an immediate lookup cannot rule out a write still in flight.
- Scope: Afero directory creation with the direct CouchDB indexer. The CouchDB client does not follow redirects for directory creates: a conflict from a replay does not describe the first attempt. Only a recognized rejection from the original request can confirm that no directory was written. If that request found no database and setup fails, return the setup error without treating the rejected write as uncertain. No change to compound sharing writes, orphan cleanup, or reuse of existing directories.
- Classic sharing changes the directory name only on a name collision. An unknown write or an ID conflict without a reusable directory does not justify another write under a different name.
