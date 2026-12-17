## 2026-12-17, [Tech] Use request attribution for Drive and Docs events

- Decision: use `middlewares.RequestAttribution` to decide whether a request can be attributed to a person in new Drive and Docs events. `GetActor` retains its existing behavior: it may name the member whose credential a shared-drive proxy uses, even when attribution is unknown. Attach a member's name or email only when it belongs to the attributed actor.
- Decided by: doubleface (Docs integration), accepting the clarification requested in [the review of #5682](https://github.com/linagora/cozy-stack/pull/5682#discussion_r4962593876) on 2026-12-17.
- Why: the same write should not name the proxy's member in Drive activity and leave its actor unknown in Docs events. This follows the [decision to attribute before substituting the proxy token](2026-12-17-drive-actor-before-proxy.md).
- Scope: attribution contract for future event consumers, including [Drive activity capture](https://github.com/linagora/cozy-stack/pull/5653). This does not change either middleware API, existing callers or ADR 019.
