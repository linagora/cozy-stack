## 2026-12-21, [Architecture] The pointer events are a consumer of the capture

- Decision: the Drive events of the pointer files come from a consumer of the capture of ADR 019, not from a hook on the writes of `io.cozy.files`. Their data is what the side services of Docs and Grist read: `metadata.externalId` (with `externalRole` and `externalCopyOf`), `mime`, `by`, `actor` for the owner of the instance, and `author` for the member of a shared drive.
- Decided by: Anton Shepilov, in a working session on 2026-12-21, replacing #5700.
- Why: ADR 019 captures the activity of Drive once, and the side services already read this payload.
- Scope: `model/pointer`, and the actions it adds to `model/capture`. Replaces the payload of #5700 (`external_id`, `rev`, `trashed`) and its hook on the writes.
