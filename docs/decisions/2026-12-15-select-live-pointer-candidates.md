## 2026-12-15, [Tech] Select live pointer candidates for one command

- Decision: Trim `dirId` and reject reserved IDs starting with `_` during validation, as for `fileId`. A `fileId` takes precedence. Otherwise use the explicit `scope`, then drive scope for a `member`, then the destination ancestry for an ensure with a `dirId`. Default to personal space only when no such hint applies.
- Decided by: agent, to be confirmed by the cozy-stack maintainer reviewing the PR.
- Why: A document can have both personal and shared drive files. If folder ancestry is needed but unavailable, guessing personal space could select the wrong file.
- Scope: Candidate selection for #5464 without pointer mutations. Document lookup may initialize its CouchDB index. Return all matches in the scope, not a choice of drive. Destination checks, authorization, fallback and trash recovery remain separate.
