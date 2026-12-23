## 2026-12-23, [Tech] Read personal pointer evidence without a live or MIME filter

- Decision: Scan all current Files rows by ID, including design rows in pagination and accounting. Require advancing pages with a retained boundary, matching totals, and unchanged Files and Sharings update sequences around the reads. Resolve relevant candidates through fresh owned drives and ancestry. A null drive page is not an empty list. Require a reported replication factor of one for both databases: status checks cannot exclude an intervening stale replica read. Keep topology out of the replication API.
- Decided by: repository owner for the read-only personal ensure slice, 2026-12-23.
- Why: a live inventory can omit renamed, trashed, legacy or pending pointers. Skipping a vanished boundary can also hide its successor. Partial results cannot establish absence or select one file.
- Scope: inactive per-document inspection, linear in Files, relying on CouchDB's current winning revisions and owned drive query. Not a transaction, a permission check, or a guard against later writes.
