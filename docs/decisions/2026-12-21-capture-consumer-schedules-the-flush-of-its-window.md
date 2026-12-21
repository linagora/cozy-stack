## 2026-12-21, [Architecture] A consumer of the capture schedules the flush of its window in the request

- Decision: Replaces [the decision of 2026-12-17, "The consumers of the capture run in the request"](2026-12-17-capture-consumers-run-in-the-request.md). `capture.Record` calls the consumers that want the event in the request, with no queue in memory. Each consumer does one cheap write (Redis or memory), never fails the request, and logs its own errors. A consumer that groups the events in a window also schedules the flush of that window on its first event: one CouchDB write per window.
- Decided by: JF-Cozy, in a conversation on 2026-12-21, applied in [#5732](https://github.com/linagora/cozy-stack/pull/5732).
- Why: `driveactivity.Count` already schedules its flush this way, and the write is made once per window.
- Scope: [ADR 019](../adr/019-adr-drive-activity-capture.md), point 2, `model/capture`, and every consumer of the capture.
