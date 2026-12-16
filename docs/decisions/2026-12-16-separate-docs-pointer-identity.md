## 2026-12-16, [Tech] Docs pointer identity is separate from ordinary file metadata

- Decision: reserve the typed `docs_pointer` field for server-owned Docs identity (external ID, role, sync timestamp and copy origin). Ordinary creates and copies leave it unset. Ordinary updates and incoming file replication keep the local value, if any; versions and ordinary outgoing file replication do not carry it. Keys in the open `metadata` map remain ordinary data even when their names match the legacy pointer keys.
- Decided by: agent for A01 of #5659, pending maintainer review.
- Why: reserving generic keys such as `metadata.externalId` globally would change existing uploads and third-party metadata, and a matching key or MIME type cannot prove who wrote a value.
- Scope: `model/vfs` and `model/sharing`. This does not enable synchronization or change the legacy check-only lookup. Before enabling pointer writes, use the protected field for authoritative lookup and define how to handle legacy candidates and mixed stack versions; never promote legacy metadata solely on the strength of its keys.
