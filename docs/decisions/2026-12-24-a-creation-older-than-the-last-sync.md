## 2026-12-24, [Tech] A creation read before the last sync creates no personal pointer

- Decision: proposed, not decided yet. A creation asked from Drive whose `asOf` is older than the mark of the last personal sync of the instance where the personal pointer would go (the instance itself, or the fallback) creates nothing, as any personal command read before the mark. A pointer in a drive is not concerned: the sync mark is personal.
- Decided by: not decided yet. Proposed by the agent that wrote the PR, after R4 of Christophe Thiriot's second review of [#5752](https://github.com/linagora/cozy-stack/pull/5752); Crash-- (CTO) confirms or rejects it.
- Why: a newer sync may have removed the document and dropped its tombstone; the creation would bring the pointer back to a person who no longer holds the document. The next sync that includes it creates the pointer, in the folder of the app.
- Scope: creation from Drive in `model/pointer`.
