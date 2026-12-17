## 2026-12-17, [Tech] Drive attributes requests before substituting the proxy token

- Decision: Drive uses the original request's resolved actor for attribution, not the file's owner, a later proxy credential or the timing of a write; when that actor cannot be established, the request has no named attribution.
- Decided by: doubleface (Docs integration), D09 local implementation handoff through leader on 2026-12-17 ([Stack extraction plan](https://github.com/linagora/cozy-stack/issues/5662)).
- Why: a drive token can identify the member authorizing the transport without identifying who acted, and two unrelated requests can write close together.
- Scope: request attribution in `web/middlewares` and the shared-drive proxy; no event schema, authorization change or cross-stack identity protocol.
