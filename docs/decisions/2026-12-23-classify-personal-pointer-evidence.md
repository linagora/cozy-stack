## 2026-12-23, [Tech] Classify personal pointer evidence before acting on an ensure

- Decision: For a root ensure without explicit placement, distinguish one live personal file with the exact server identity from absence and ambiguity. Both a hit and absence require complete evidence, including trash, pending copies and legacy entries. Propagate read errors and select nothing on incomplete or conflicting evidence.
- Decided by: repository owner, private Jalon A planning, 2026-12-23.
- Why: a live lookup omits entries that can make a second creation incorrect. A pending copy can still carry its source ID. A final protected ID takes precedence over ordinary metadata. A rename may change the MIME without removing the protected ID, so a mismatch is not absence. Entries known to be live in a shared drive are outside personal placement.
- Scope: local decision only. No inventory traversal, command dispatch, authorization, write, or persistent replay guarantee. An absent result describes the supplied observations, not permission to create.
