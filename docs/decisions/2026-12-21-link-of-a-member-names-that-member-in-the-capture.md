## 2026-12-21, [Product] A link of a member names that member in the capture

- Decision: a write made in a shared drive through a link of a member gives an event that names that member, on the proxy of the same stack as on the HTTP one. The visitor of a direct link and the holder of a preview code who has not accepted the sharing stay anonymous.
- Decided by: JF-Cozy, on a [review comment](https://github.com/linagora/cozy-stack/pull/5653#discussion_r4967516816) by Anton Shepilov.
- Why: from another stack, the owner only sees the drive code of the member, and the same write must not name different actors depending on where the instances live.
- Scope: `web/middlewares/capture.go` and the consumers of `model/capture`, the pointer events included (`by: member`, with `author`). For the capture only, an exception to [Drive attributes requests before substituting the proxy token](2026-12-17-drive-actor-before-proxy.md) and to [Use request attribution for Drive and Docs events](2026-12-17-use-request-attribution-for-events.md): `RequestAttribution` does not change.
