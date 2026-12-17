## 2026-12-17, [Tech] Use one directory check for drive lookup and pointer placement

- Decision: Validate the entire parent chain for both operations, including paths, trash and reserved sharing folders. Follow parent IDs past a path mismatch to recognize reserved subtrees after a partial rename. Skip existing files there without discarding other matches, but refuse those folders as destinations and never cache an inconsistent chain. Distinguish a missing target, a missing ancestor and an unavailable files database. Only batch lookup may reuse a verified suffix, rereading the parent if its cached path disagrees with the child. For an existing file, its containing folder is a parent, not the lookup target.
- Decided by: agent, following the review of #5692.
- Why: A broken hierarchy must not classify a pointer as personal or in a drive. A cached location cannot establish where a new entry may be placed.
- Scope: Directory validation only. Drive selection and membership checks remain separate.
