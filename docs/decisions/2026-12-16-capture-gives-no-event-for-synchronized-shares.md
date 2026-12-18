## 2026-12-16, [Product] The capture gives no event for the synchronized shares nor the instance moves

- Decision: in the capture of the Drive activity, what the replication of a synchronized share and the import of an instance write gives no event.
- Decided by: Anton Shepilov, relayed by JF-Cozy in a [comment on the issue](https://github.com/linagora/twake-drive/issues/4706#issuecomment-7768610468).
- Why: the ADRs and the implementation do not need to support these two cases.
- Scope: [ADR 019](../adr/019-adr-drive-activity-capture.md), `model/capture`. A member of a synchronized share who writes on the owner's instance with a share code still gives an event (`captureVia` in `web/middlewares/capture.go`): the notifications leave these events out.
