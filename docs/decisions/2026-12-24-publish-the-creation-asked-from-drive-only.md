## 2026-12-24, [Product] Publish the creation of a pointer only when Drive asked for it

- Decision: Stack publishes `com.twake.drive.file.created.v1` only for a pointer it created from an `ensure` with `dirId` and `proof`, a creation a person asked for from a folder of Drive. The other pointers it creates (a personal `ensure` or `sync`) publish nothing.
- Decided by: Crash-- (CTO), 2026-12-24, on the question Q1 of the step 5 note.
- Why: the event brings the proof back to the side service, which gives it to Docs to set the access of the drive. Publishing every creation would publish more.
- Scope: pointer events in `model/pointer`.
