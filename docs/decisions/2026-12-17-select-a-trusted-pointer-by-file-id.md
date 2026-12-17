## 2026-12-17, [Tech] Select a named pointer using only its server-owned identity

- Decision: For future updates that name a file ID, look up only that file and require an eligible live entry with matching MIME and server-owned external ID and no pending copy origin. Do not treat a miss as a reason to create a pointer or to look up another file by document ID. Leave legacy metadata lookups as read-only candidate discovery.
- Decided by: agent for the first part of the create/update work in #5660, pending maintainer review.
- Why: A document can have several entries, and ordinary file metadata cannot attest which one the service owns. An absent, trashed or copied file is not interchangeable with another entry.
- Scope: Lookup only; not connected to a command handler. The caller still needs to check the destination, recipient rights, identity and freshness before writing. Legacy migration and writes are separate decisions.
