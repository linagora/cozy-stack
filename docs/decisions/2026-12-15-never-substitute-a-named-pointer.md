## 2026-12-15, [Tech] Never substitute another pointer for a named file

- Decision: When a command supplies a file ID, look up only that file. Return its current scope with the live candidate after the same document, MIME and placement checks as for an external ID lookup.
- Decided by: agent, to be confirmed by the cozy-stack maintainer reviewing the PR.
- Why: Retrying a removal after its target disappeared must not select another representation of the document.
- Scope: `model/pointer` read only. A miss does not authorize creation or fallback. Pending copies and restores need separate handling.
