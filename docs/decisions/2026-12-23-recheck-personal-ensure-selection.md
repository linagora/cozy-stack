## 2026-12-23, [Tech] Recheck the selected personal pointer before considering a mutation

- Decision: For a singleton personal ensure within a pre-established target, inspect the document and reread any unique match by its exact Files ID with a fresh scope resolver. A missing, changed-identity or out-of-scope result after selection is ambiguous, not absence. The envelope folder is wire syntax, not the destination.
- Decided by: Stack integration worker for the local, inactive assembly of #5663 and #5660.
- Why: Treating a failed reread as absence could turn a concurrent change into a second creation. Selecting a revision does not keep it current through a later write.
- Scope: Read phase only. The test binds a synthetic grant. No registered consumer, permission source, placement, creation, update or replay policy.
