## 2026-12-18, [Tech] Exclude pending pointer copies from event capture

- Decision: Skip Docs pointers with the protected pending-copy marker `copyOf`. A file update must be eligible both before and after the write; for a purge, the capture inspects the deleted file and uses the acknowledged tombstone revision.
- Why: A pending copy still refers to another document and is not an independent Docs pointer. Ordinary app metadata cannot identify a pending copy.
- Scope: inactive capture only. This does not start or complete a copy, or enable delivery.
