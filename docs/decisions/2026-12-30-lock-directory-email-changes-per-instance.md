## 2026-12-30, [Tech] Lock directory email changes per instance

- Decision: directory email writers take the instance lock before checking the event date, then the destination email lock before checking ownership and saving both documents.
- Decided by: Anton Shepilov, private review discussion of [#5775](https://github.com/linagora/cozy-stack/pull/5775), 2026-12-30.
- Why: the creation and update queues run independently, and a CouchDB revision conflict on the instance cannot undo a settings write. Unrelated instances changing to different addresses can proceed together.
- Scope: `pkg/rabbitmq` and `model/instance`, including `lifecycle.Patch`.
