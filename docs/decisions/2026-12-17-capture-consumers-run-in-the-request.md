## 2026-12-17, [Architecture] The consumers of the capture run in the request

- Decision: `capture.Record` calls the consumers that want the event in the request, with no queue in memory. Each consumer does one cheap write (Redis or memory), never fails the request, and logs its own errors.
- Decided by: Anton Shepilov, [review comment](https://github.com/linagora/cozy-stack/pull/5653#discussion_r4960125478)
- Why: a queue in memory loses its events when the stack restarts, and `driveactivity.Count` and the recents already write in the request.
- Scope: [ADR 019](../adr/019-adr-drive-activity-capture.md), `model/capture`, and every consumer of the capture.
