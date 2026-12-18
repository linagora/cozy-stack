## 2026-12-16, [Architecture] Each route records its own writes in the capture

- Decision: the events of the capture come from `capture.Record`, which a route calls right after its write. No hook on the writes of `io.cozy.files`, and no mark on the documents.
- Decided by: JF-Cozy, in a conversation on 2026-12-16, on a [comment](https://github.com/linagora/cozy-stack/pull/5653#issuecomment-7776671431) by Anton Shepilov.
- Why: the hook saw the writes that no route reports, but those give no event, and each route had to set the mark by hand.
- Scope: [ADR 019](../adr/019-adr-drive-activity-capture.md), `model/capture`, and the routes that write files and folders.
